// placement 는 objstore 의 배치 서비스다(spec/objstore-design.md 10절).
//
//	placement serve         HTTP 서버(기본)
//	placement healthcheck   자기 /health 를 부른다(compose healthcheck 용)
//
// 환경 변수:
//
//	PLACEMENT_ADDR            기본 :8081
//	PLACEMENT_DATA_DIR        기본 /data (placement.db)
//	PLACEMENT_TOKEN           클러스터 공유 토큰. 비어 있으면 기동하지 않는다
//	PLACEMENT_REPLICAS        그룹 크기(복제 수), 기본 3
//	PLACEMENT_GROUPS          유지할 그룹 수, 기본 3
//	PLACEMENT_NODE_TIMEOUT    하트비트가 이만큼 없으면 다운, 기본 15s
//	PLACEMENT_STARTUP_GRACE   기동 후 이 시간 동안은 새 그룹을 만들지 않는다, 기본 20s
//	PLACEMENT_REPLACE_AFTER   이만큼 다운인 구성원은 대체하고 재복제한다, 기본 5m
//	PLACEMENT_EC_PROFILES     유지할 소거 코드 그룹, "부호:그룹 수" 쉼표 구분(예: 4+2:1,8+4:1). 기본 없음(끔)
//	PLACEMENT_EC_GROUPS       (옛 설정) PLACEMENT_EC_PROFILES 가 비어 있을 때만 "4+2:N" 으로 읽는다
//	PLACEMENT_EC_MIN_SIZE     이 크기 이상의 blob 은 소거 코드 그룹에 쓴다, 기본 1048576
//	PLACEMENT_EC_WIDE_MIN_SIZE 이 크기 이상의 blob 은 가장 넓은 부호(8+4)부터 고른다, 기본 4194304
//	PLACEMENT_REBALANCE       on | off — 쏠린 그룹의 구성원을 덜 쓰인 노드로 옮긴다(계획된 대체, spec 12절), 기본 on
//	PLACEMENT_REBALANCE_INTERVAL 옮길 것을 찾는 주기, 기본 30s
//	PLACEMENT_REBALANCE_DRAIN 옮기기를 정한 뒤 복사를 시작하기까지 기다림(진행 중인 쓰기가 끝나게), 기본 30s
//	PLACEMENT_REBALANCE_RATE  옮기는 복사의 초당 바이트 상한(데이터 노드가 지킨다), 기본 33554432(32 MiB/s), -1 이면 무제한
//	PLACEMENT_PROBE_TIMEOUT   의심 보고를 받으면 그 노드의 /health 를 직접 찔러 보는 제한 시간(spec 13절), 기본 1s
//	PLACEMENT_WRITE_COOLDOWN  쓰기 실패 보고(그룹 실림)면 그 그룹을 쓰기 배정에서 빼 두는 시간(spec 13절), 기본 5s
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/sajacaros/mini-drive/objstore/placement/internal/placement"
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
	var err error
	switch cmd {
	case "serve":
		err = serve(log)
	case "healthcheck":
		err = healthcheck()
	default:
		err = fmt.Errorf("알 수 없는 명령 %q (serve | healthcheck)", cmd)
	}
	if err != nil {
		log.Error("종료", "err", err)
		os.Exit(1)
	}
}

func serve(log *slog.Logger) error {
	token := os.Getenv("PLACEMENT_TOKEN")
	if token == "" {
		return errors.New("PLACEMENT_TOKEN 이 비어 있다")
	}
	cfg := placement.Config{Log: log}
	var err error
	if cfg.Replicas, err = strconv.Atoi(env("PLACEMENT_REPLICAS", "3")); err != nil {
		return fmt.Errorf("PLACEMENT_REPLICAS: %w", err)
	}
	if cfg.DesiredGroups, err = strconv.Atoi(env("PLACEMENT_GROUPS", "3")); err != nil {
		return fmt.Errorf("PLACEMENT_GROUPS: %w", err)
	}
	if cfg.NodeTimeout, err = time.ParseDuration(env("PLACEMENT_NODE_TIMEOUT", "15s")); err != nil {
		return fmt.Errorf("PLACEMENT_NODE_TIMEOUT: %w", err)
	}
	if cfg.StartupGrace, err = time.ParseDuration(env("PLACEMENT_STARTUP_GRACE", "20s")); err != nil {
		return fmt.Errorf("PLACEMENT_STARTUP_GRACE: %w", err)
	}
	if cfg.ReplaceAfter, err = time.ParseDuration(env("PLACEMENT_REPLACE_AFTER", "5m")); err != nil {
		return fmt.Errorf("PLACEMENT_REPLACE_AFTER: %w", err)
	}
	profiles := os.Getenv("PLACEMENT_EC_PROFILES")
	if legacy := os.Getenv("PLACEMENT_EC_GROUPS"); profiles == "" && legacy != "" {
		// 3-3 의 설정. 그때 부호는 4+2 하나뿐이었다
		if _, err := strconv.Atoi(legacy); err != nil {
			return fmt.Errorf("PLACEMENT_EC_GROUPS: %w", err)
		}
		profiles = "4+2:" + legacy
		log.Warn("PLACEMENT_EC_GROUPS 는 옛 설정이다 — PLACEMENT_EC_PROFILES 로 바꿔라", "as", profiles)
	}
	if cfg.ECProfiles, err = placement.ParseECProfiles(profiles); err != nil {
		return fmt.Errorf("PLACEMENT_EC_PROFILES: %w", err)
	}
	if cfg.ECMinSize, err = strconv.ParseInt(env("PLACEMENT_EC_MIN_SIZE", "1048576"), 10, 64); err != nil {
		return fmt.Errorf("PLACEMENT_EC_MIN_SIZE: %w", err)
	}
	if cfg.ECWideMinSize, err = strconv.ParseInt(env("PLACEMENT_EC_WIDE_MIN_SIZE", "4194304"), 10, 64); err != nil {
		return fmt.Errorf("PLACEMENT_EC_WIDE_MIN_SIZE: %w", err)
	}
	switch v := env("PLACEMENT_REBALANCE", "on"); v {
	case "on", "true", "1":
		cfg.Rebalance = true
	case "off", "false", "0":
	default:
		return fmt.Errorf("PLACEMENT_REBALANCE: on 또는 off 여야 한다(%q)", v)
	}
	if cfg.RebalanceInterval, err = time.ParseDuration(env("PLACEMENT_REBALANCE_INTERVAL", "30s")); err != nil {
		return fmt.Errorf("PLACEMENT_REBALANCE_INTERVAL: %w", err)
	}
	if cfg.RebalanceDrain, err = time.ParseDuration(env("PLACEMENT_REBALANCE_DRAIN", "30s")); err != nil {
		return fmt.Errorf("PLACEMENT_REBALANCE_DRAIN: %w", err)
	}
	if cfg.RebalanceRate, err = strconv.ParseInt(env("PLACEMENT_REBALANCE_RATE", "33554432"), 10, 64); err != nil {
		return fmt.Errorf("PLACEMENT_REBALANCE_RATE: %w", err)
	}
	if cfg.ProbeTimeout, err = time.ParseDuration(env("PLACEMENT_PROBE_TIMEOUT", "1s")); err != nil {
		return fmt.Errorf("PLACEMENT_PROBE_TIMEOUT: %w", err)
	}
	if cfg.WriteCooldown, err = time.ParseDuration(env("PLACEMENT_WRITE_COOLDOWN", "5s")); err != nil {
		return fmt.Errorf("PLACEMENT_WRITE_COOLDOWN: %w", err)
	}
	dir := env("PLACEMENT_DATA_DIR", "/data")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	svc, err := placement.Open(filepath.Join(dir, "placement.db"), cfg)
	if err != nil {
		return err
	}
	defer svc.Close()

	srv := &http.Server{Addr: env("PLACEMENT_ADDR", ":8081"), Handler: placement.Handler(svc, token, log),
		ReadHeaderTimeout: 10 * time.Second}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := svc.Reconcile(); err != nil {
					log.Error("클러스터 맵 맞추기 실패", "err", err)
				}
			}
		}
	}()
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("placement 기동", "addr", srv.Addr, "replicas", cfg.Replicas, "groups", cfg.DesiredGroups,
		"ec_profiles", profiles, "ec_min_size", cfg.ECMinSize, "ec_wide_min_size", cfg.ECWideMinSize,
		"rebalance", cfg.Rebalance, "rebalance_interval", cfg.RebalanceInterval.String(),
		"rebalance_drain", cfg.RebalanceDrain.String(), "rebalance_rate", cfg.RebalanceRate)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return srv.Shutdown(shutdownCtx)
}

func healthcheck() error {
	addr := env("PLACEMENT_ADDR", ":8081")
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
