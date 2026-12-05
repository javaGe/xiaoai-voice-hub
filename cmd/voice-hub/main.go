package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/xiaoai-voice-hub/xiaoai-voice-hub/internal/audio"
	"github.com/xiaoai-voice-hub/xiaoai-voice-hub/internal/config"
	"github.com/xiaoai-voice-hub/xiaoai-voice-hub/internal/engine"
	"github.com/xiaoai-voice-hub/xiaoai-voice-hub/internal/engine/geminilive"
	"github.com/xiaoai-voice-hub/xiaoai-voice-hub/internal/gateway"
	"github.com/xiaoai-voice-hub/xiaoai-voice-hub/internal/session"
	"github.com/xiaoai-voice-hub/xiaoai-voice-hub/internal/skills"
	coreSkills "github.com/xiaoai-voice-hub/xiaoai-voice-hub/internal/skills/core"
	"github.com/xiaoai-voice-hub/xiaoai-voice-hub/internal/telemetry"
)

func main() {
	configPath := flag.String("config", "config.yaml", "YAML 配置文件路径")
	captureBackendFlag := flag.String("capture-backend", "", "可选覆盖音箱采集后端：usock 或 noop")
	flag.Parse()

	cfg, err := config.Load(*configPath)
	if err != nil {
		log.Fatalf("❌ 加载配置失败: %v", err)
	}
	if *captureBackendFlag != "" {
		cfg.Speaker.CaptureBackend = *captureBackendFlag
		if err := cfg.NormalizeAndValidate(os.LookupEnv); err != nil {
			log.Fatalf("❌ 命令行参数校验失败: %v", err)
		}
	}

	// Phase 1 默认运行已验证稳定的 native_live（Phase 2 接入 modular 后按配置路由）
	activeMode := engine.Mode(cfg.Dialog.DefaultMode)
	if activeMode == engine.ModeModular {
		log.Println("ℹ️ 当前为 Phase 1（模式 A 模块化管道将在 Phase 2 交付），自动回退使用 native_live（Gemini Live 惰性按需连接）")
		activeMode = engine.ModeNativeLive
	}

	telStore, err := telemetry.NewStore(telemetry.Options{
		Enabled:        cfg.Telemetry.Enabled,
		DataDir:        cfg.Telemetry.DataDir,
		MaxRecords:     cfg.Telemetry.MaxDialogRecords,
		MaxBytes:       cfg.Telemetry.MaxDialogBytes,
		CaptureBackend: cfg.Speaker.CaptureBackend,
		Mode:           string(activeMode),
		Model:          cfg.Engines.NativeLive.Model,
		Voice:          cfg.Engines.NativeLive.Speech.Voice,
		IdleTimeoutSec: cfg.Dialog.IdleTimeoutSec,
	})
	if err != nil {
		log.Fatalf("❌ 初始化遥测存储失败: %v", err)
	}

	skillReg := skills.NewRegistry(skills.RegistryOptions{
		MaxResultChars:  cfg.Skills.MaxResultChars,
		ConfirmHighRisk: cfg.Skills.ConfirmHighRisk,
	})
	if cfg.Skills.Builtin.Time.Enabled {
		if err := skillReg.Register(coreSkills.NewCurrentTimeTool(cfg.Skills.Builtin.Time.DefaultTimezone)); err != nil {
			log.Fatalf("❌ 注册 get_current_time 工具失败: %v", err)
		}
	}

	router := engine.NewRouter(activeMode)
	geminiEngine := geminilive.NewEngine(cfg.Engines.NativeLive, skillReg)
	router.Register(geminiEngine)

	var (
		gwServer    *gateway.Server
		coordinator *session.Coordinator
	)

	bytesPerSec := cfg.Speaker.Play.SampleRate * (cfg.Speaker.Play.BitsPerSample / 8) * cfg.Speaker.Play.Channels
	pacer := audio.NewPacer(
		bytesPerSec,
		cfg.Speaker.Pacer.FrameBytes,
		time.Duration(cfg.Speaker.Pacer.PreRollMs)*time.Millisecond,
		func(frame []byte) error {
			if gwServer == nil {
				return nil
			}
			return gwServer.SendPlayStream(frame)
		},
	)
	defer pacer.Close()

	gwServer = gateway.NewServer(cfg, gateway.Callbacks{
		OnConnect: func(_ string) {
			coordinator.ResetForConnection()
			telStore.OnSpeakerConnect()
		},
		OnDisconnect: func(_ string) {
			coordinator.ResetForConnection()
			telStore.OnSpeakerDisconnect()
		},
		OnEvent: func(ev gateway.Event) {
			coordinator.OnSpeakerEvent(ev)
		},
		OnRecordStream: func(pcm16k []byte) {
			coordinator.OnRecordAudio(pcm16k)
		},
	})

	coordinator = session.NewCoordinator(cfg, router, pacer, gwServer, telStore)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if cfg.Speaker.CaptureBackend == "noop" {
		_ = geminiEngine.Activate(ctx, "startup_noop", "")
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := geminiEngine.Start(ctx, coordinator.EngineCallbacks()); err != nil {
			log.Printf("❌ Gemini Live engine exited: %v", err)
		}
	}()

	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := gwServer.ListenAndServe(ctx); err != nil {
			log.Printf("❌ Gateway server error: %v", err)
			stop()
		}
	}()

	// Periodic telemetry counter flush
	wg.Add(1)
	go func() {
		defer wg.Done()
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				telStore.UpdateMicCounters(
					coordinator.RecChunks.Load(),
					coordinator.SentAudioChunks.Load(),
					coordinator.RecDropSpeaking.Load(),
				)
			}
		}
	}()

	log.Printf("✅ XiaoAI Voice Hub 已启动")
	log.Printf("   监听: %s:%d (WSS Keepalive=%ds, PlayChunk<=%dB)",
		cfg.Server.Host, cfg.Server.Port, cfg.Server.WSKeepaliveIntervalSec, cfg.Server.PlayChunkMaxBytes)
	log.Printf("   模式: %s (采集后端: %s, 休眠超时: %ds)", activeMode, cfg.Speaker.CaptureBackend, cfg.Dialog.IdleTimeoutSec)
	log.Printf("   模型: %s (音色: %s, 惰性建连: %v)",
		cfg.Engines.NativeLive.Model, cfg.Engines.NativeLive.Speech.Voice, cfg.Engines.NativeLive.LazyConnect)
	log.Printf("   节流: 1.0x AudioPacer (frame=%dB, preRoll=%dms, tailGuard=%dms)",
		cfg.Speaker.Pacer.FrameBytes, cfg.Speaker.Pacer.PreRollMs, cfg.Speaker.Pacer.TailGuardMs)
	log.Printf("   技能: 已注册 %d 个工具", len(skillReg.List()))

	wg.Wait()
	log.Println("👋 XiaoAI Voice Hub 已优雅退出")
}
