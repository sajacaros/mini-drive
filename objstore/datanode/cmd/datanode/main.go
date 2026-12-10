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
//	DATANODE_PLACEMENT_URL         배치 서비스 주소. 비면 하트비트를 보내지 않는다(단일 노드)
//	                               닿지 못한 다른 노드도 여기 /suspect 로 알린다(spec 8.2절, 같은 대상은 5초에 한 번)
//	DATANODE_ID                    배치 서비스에 알리는 노드 id(재기동해도 같아야 한다)
//	DATANODE_DC / DATANODE_HOST    가상 클러스터 맵의 위치(spec 6.5절). DC 기본 default(옛 DATANODE_ZONE 이 있으면 그것),
//	                               HOST 기본 노드 id
//	DATANODE_PUBLIC_URL            다른 노드·API 가 이 노드에 닿는 주소
//	DATANODE_TOKEN       클러스터 공유 토큰(API·다른 노드·배치 서비스). 비어 있으면 기동하지 않는다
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

	"github.com/sajacaros/mini-drive/objstore/datanode/internal/cluster"
	"github.com/sajacaros/mini-drive/objstore/datanode/internal/server"
	"github.com/sajacaros/mini-drive/objstore/datanode/internal/store"
	"github.com/sajacaros/mini-drive/objstore/datanode/internal/suspect"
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
				"shards", rep.Shards, "corrupt", rep.Corrupt, "tail_bytes", rep.TailBytes, "deletes_lost", rep.DeletesLost)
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
	// 동시 쓰기 볼륨 수(spec 3.2절). 비우면 GOMAXPROCS ≤ 2 는 그 수, 아니면 ⌈log2 GOMAXPROCS⌉.
	if v := os.Getenv("DATANODE_WRITE_VOLUMES"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			return fmt.Errorf("DATANODE_WRITE_VOLUMES: 1 이상의 정수여야 한다(%q)", v)
		}
		opts.WriteVolumes = n
	}
	// 남은 공간이 이보다 적은 쓰기 볼륨은 자리가 필요할 때 봉인한다(바이트, 기본 16 MiB).
	if v := os.Getenv("DATANODE_SEAL_SLACK"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			return fmt.Errorf("DATANODE_SEAL_SLACK: 1 이상의 바이트 수여야 한다(%q)", v)
		}
		opts.SealSlack = n
	}
	// 봉인 체크섬 계산(spec 5.4절)도 스크럽과 같은 읽기 속도 상한을 쓴다 — 1 GiB 볼륨을 봉인할 때마다 디스크를 독차지하지 않게
	scrubRateMB, err := strconv.ParseInt(env("DATANODE_SCRUB_RATE_MB", "50"), 10, 64)
	if err != nil || scrubRateMB < 0 {
		return fmt.Errorf("DATANODE_SCRUB_RATE_MB 는 0 이상의 정수다")
	}
	opts.SealChecksumRate = scrubRateMB << 20
	st, rep, err := store.Open(dir, opts)
	if err != nil {
		return err
	}
	defer st.Close()
	for vol, n := range rep.Truncated {
		log.Warn("쓰다 만 볼륨 꼬리를 잘라 냈다", "volume", vol, "bytes", n)
	}

	// 닿지 못한 노드를 배치 서비스에 알린다(spec 8.2절). 배치 서비스가 없으면(단일 노드) nil — 알리지 않는다
	var reporter *suspect.Reporter
	if placement := os.Getenv("DATANODE_PLACEMENT_URL"); placement != "" {
		reporter = suspect.New(os.Getenv("DATANODE_ID"), placement, token, log)
	}
	srv := &http.Server{
		Addr:              env("DATANODE_ADDR", ":8080"),
		Handler:           server.New(st, token, log, server.WithSuspectReporter(reporter)),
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
	if err := startHeartbeat(ctx, log, st, dir, token, reporter); err != nil {
		return err
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("datanode 기동", "addr", srv.Addr, "dir", dir, "write_volumes", st.WriteVolumeLimit(),
		"open_write_volumes", rep.WriteVolumes)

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

// startCompaction 은 주기적으로 압축을 돌린다(spec/objstore-design.md 5.2절).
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

// startScrubbing 은 주기적으로 스크럽을 돌린다(spec/objstore-design.md 5.4절).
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
					log.Error("스크럽: 손상된 blob 발견", "new_corrupt", rep.NewCorrupt, "checked", rep.Checked,
						"mismatch_volumes", rep.MismatchVolumes)
				default:
					log.Info("스크럽 완료", "checked", rep.Checked, "bytes", rep.Bytes, "fast_volumes", rep.FastVolumes,
						"mismatch_volumes", rep.MismatchVolumes, "backfilled_volumes", rep.BackfilledVolumes)
				}
			}
		}
	}()
	return nil
}

// startHeartbeat 는 배치 서비스에 하트비트를 보낸다(spec/objstore-design.md 8.4절).
func startHeartbeat(ctx context.Context, log *slog.Logger, st *store.Store, dir, token string,
	suspects *suspect.Reporter) error {
	placement := os.Getenv("DATANODE_PLACEMENT_URL")
	if placement == "" {
		log.Info("배치 서비스 없음 — 단일 노드로 동작")
		return nil
	}
	identity := cluster.Identity{ID: os.Getenv("DATANODE_ID"), URL: os.Getenv("DATANODE_PUBLIC_URL"),
		DC: env("DATANODE_DC", env("DATANODE_ZONE", "default")), Host: env("DATANODE_HOST", os.Getenv("DATANODE_ID"))}
	if identity.ID == "" || identity.URL == "" {
		return errors.New("배치 서비스를 쓰려면 DATANODE_ID·DATANODE_PUBLIC_URL 이 필요하다")
	}
	interval, err := time.ParseDuration(env("DATANODE_HEARTBEAT_INTERVAL", "5s"))
	if err != nil {
		return fmt.Errorf("DATANODE_HEARTBEAT_INTERVAL: %w", err)
	}
	syncer := cluster.NewSyncer(st, token, log)
	syncer.SetSuspectReporter(suspects)
	reporter := cluster.NewReporter(identity, placement, token, dir, st, log, syncer)
	go reporter.Run(ctx, interval)

	// 손상 사본 수리(spec 3.5·5.4절): 읽기 검증·스크러버가 손상 표시를 적으면 바로, 아니면 주기마다 같은 그룹의 성한 사본으로 고친다
	healEvery, err := time.ParseDuration(env("DATANODE_HEAL_INTERVAL", "1m"))
	if err != nil || healEvery <= 0 {
		return fmt.Errorf("DATANODE_HEAL_INTERVAL: 양의 시간이어야 한다(%q)", env("DATANODE_HEAL_INTERVAL", "1m"))
	}
	healer := cluster.NewHealer(st, syncer, placement, token, identity.URL, log)
	st.SetCorruptHook(func(store.BlobID, uint32) { healer.Kick() })
	go healer.Run(ctx, healEvery)
	log.Info("하트비트 시작", "placement", placement, "id", identity.ID, "dc", identity.DC, "host", identity.Host)
	return nil
}
