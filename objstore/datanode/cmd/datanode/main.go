// datanode 는 objstore 의 데이터 노드다.
//
//	datanode serve           HTTP 서버(기본)
//	datanode rebuild-index   data.db 를 볼륨 파일로부터 다시 만든다(서버를 멈춘 뒤에)
//	datanode healthcheck     자기 /health 를 부른다(이미지에 curl 이 없어 compose healthcheck 용)
//
// 설정은 환경 변수로 받는다.
//
//	DATANODE_ADDR        기본 :8080
//	DATANODE_DATA_DIR    기본 /data
//	DATANODE_VOLUME_MAX  볼륨 봉인 크기(바이트), 기본 1 GiB
//	DATANODE_COMPACT_INTERVAL      압축 주기(Go duration, 기본 1h, 0 이면 끔)
//	DATANODE_COMPACT_MIN_GARBAGE   이 비율 이상 쓰레기인 봉인 볼륨만 압축(기본 0.5)
//	DATANODE_SCRUB_INTERVAL        스크럽 주기(기본 24h, 0 이면 끔)
//	DATANODE_SCRUB_RATE_MB         스크럽 읽기 속도 상한(MiB/s, 기본 50)
//	DATANODE_TOKEN       API 서비스와 공유하는 토큰. 비어 있으면 기동하지 않는다
//	                     (DATANODE_INSECURE_NO_TOKEN=1 이면 인증 없이 기동 — 로컬 실험용)
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/sajacaros/mini-drive/objstore/datanode/internal/server"
	"github.com/sajacaros/mini-drive/objstore/datanode/internal/store"
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	cmd := "serve"
	if len(os.Args) > 1 {
		cmd = os.Args[1]
	}
	dir := env("DATANODE_DATA_DIR", "/data")

	var err error
	switch cmd {
	case "serve":
		err = serve(log, dir)
	case "healthcheck":
		err = healthcheck()
	case "rebuild-index":
		var rep store.RebuildReport
		rep, err = store.RebuildIndex(dir)
		if err == nil {
			log.Info("매핑 재구성 완료", "volumes", rep.Volumes, "blobs", rep.Blobs,
				"corrupt", rep.Corrupt, "tail_bytes", rep.TailBytes, "deletes_lost", rep.DeletesLost)
		}
	default:
		err = fmt.Errorf("알 수 없는 명령 %q (serve | rebuild-index | healthcheck)", cmd)
	}
	if err != nil {
		log.Error("종료", "err", err)
		os.Exit(1)
	}
}

func serve(log *slog.Logger, dir string) error {
	token := os.Getenv("DATANODE_TOKEN")
	if token == "" && os.Getenv("DATANODE_INSECURE_NO_TOKEN") != "1" {
		return errors.New("DATANODE_TOKEN 이 비어 있다")
	}
	var opts store.Options
	if v := os.Getenv("DATANODE_VOLUME_MAX"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return fmt.Errorf("DATANODE_VOLUME_MAX: %w", err)
		}
		opts.VolumeMax = n
	}
	st, rep, err := store.Open(dir, opts)
	if err != nil {
		return err
	}
	defer st.Close()
	if rep.TruncatedBytes > 0 {
		log.Warn("쓰다 만 볼륨 꼬리를 잘라 냈다", "volume", rep.TruncatedVolume, "bytes", rep.TruncatedBytes)
	}

	srv := &http.Server{
		Addr:              env("DATANODE_ADDR", ":8080"),
		Handler:           server.New(st, token, log),
		ReadHeaderTimeout: 10 * time.Second,
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := startCompaction(ctx, log, st); err != nil {
		return err
	}
	if err := startScrubbing(ctx, log, st); err != nil {
		return err
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("datanode 기동", "addr", srv.Addr, "dir", dir)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

func healthcheck() error {
	addr := env("DATANODE_ADDR", ":8080")
	if addr[0] == ':' {
		addr = "127.0.0.1" + addr
	}
	c := http.Client{Timeout: 3 * time.Second}
	res, err := c.Get("http://" + addr + "/health")
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("health %d", res.StatusCode)
	}
	return nil
}

// startCompaction 은 주기적으로 압축을 돌린다(spec/objstore-design.md 9.2절).
func startCompaction(ctx context.Context, log *slog.Logger, st *store.Store) error {
	interval, err := time.ParseDuration(env("DATANODE_COMPACT_INTERVAL", "1h"))
	if err != nil {
		return fmt.Errorf("DATANODE_COMPACT_INTERVAL: %w", err)
	}
	ratio, err := strconv.ParseFloat(env("DATANODE_COMPACT_MIN_GARBAGE", "0.5"), 64)
	if err != nil || ratio < 0 || ratio > 1 {
		return fmt.Errorf("DATANODE_COMPACT_MIN_GARBAGE 는 0~1 이다")
	}
	if interval <= 0 {
		log.Info("주기 압축 꺼짐")
		return nil
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				rep, err := st.Compact(ratio)
				if err != nil {
					log.Error("주기 압축 실패", "err", err)
				} else if rep.Volumes > 0 {
					log.Info("주기 압축", "volumes", rep.Volumes, "moved_blobs", rep.MovedBlobs, "reclaimed_bytes", rep.ReclaimedBytes)
				}
			}
		}
	}()
	return nil
}

// startScrubbing 은 주기적으로 스크럽을 돌린다(spec/objstore-design.md 9.5절).
func startScrubbing(ctx context.Context, log *slog.Logger, st *store.Store) error {
	interval, err := time.ParseDuration(env("DATANODE_SCRUB_INTERVAL", "24h"))
	if err != nil {
		return fmt.Errorf("DATANODE_SCRUB_INTERVAL: %w", err)
	}
	rateMB, err := strconv.ParseInt(env("DATANODE_SCRUB_RATE_MB", "50"), 10, 64)
	if err != nil || rateMB < 0 {
		return fmt.Errorf("DATANODE_SCRUB_RATE_MB 는 0 이상의 정수다")
	}
	if interval <= 0 {
		log.Info("주기 스크럽 꺼짐")
		return nil
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				rep, err := st.Scrub(rateMB << 20)
				switch {
				case err != nil:
					log.Error("스크럽 실패", "err", err)
				case rep.NewCorrupt > 0:
					log.Error("스크럽: 손상된 blob 발견", "new_corrupt", rep.NewCorrupt, "checked", rep.Checked)
				default:
					log.Info("스크럽 완료", "checked", rep.Checked, "bytes", rep.Bytes)
				}
			}
		}
	}()
	return nil
}
