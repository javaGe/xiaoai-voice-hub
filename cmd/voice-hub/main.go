package main

import (
	"context"
	"encoding/json"
	"flag"
	"log"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/javaGe/xiaoai-voice-hub/internal/agent"
	"github.com/javaGe/xiaoai-voice-hub/internal/audio"
	"github.com/javaGe/xiaoai-voice-hub/internal/config"
	"github.com/javaGe/xiaoai-voice-hub/internal/engine"
	"github.com/javaGe/xiaoai-voice-hub/internal/engine/geminilive"
	"github.com/javaGe/xiaoai-voice-hub/internal/engine/modular"
	"github.com/javaGe/xiaoai-voice-hub/internal/gateway"
	"github.com/javaGe/xiaoai-voice-hub/internal/media"
	"github.com/javaGe/xiaoai-voice-hub/internal/session"
	"github.com/javaGe/xiaoai-voice-hub/internal/skills"
	coreSkills "github.com/javaGe/xiaoai-voice-hub/internal/skills/core"
	speakerSkills "github.com/javaGe/xiaoai-voice-hub/internal/skills/speaker"
	"github.com/javaGe/xiaoai-voice-hub/internal/stt"
	"github.com/javaGe/xiaoai-voice-hub/internal/telemetry"
	"github.com/javaGe/xiaoai-voice-hub/internal/tts"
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

	skillReg := skills.NewRegistry(skills.RegistryOptions{
		MaxResultChars:  cfg.Skills.MaxResultChars,
		ConfirmHighRisk: cfg.Skills.ConfirmHighRisk,
	})
	if cfg.Skills.Builtin.Time.Enabled {
		if err := skillReg.Register(coreSkills.NewCurrentTimeTool(cfg.Skills.Builtin.Time.DefaultTimezone)); err != nil {
			log.Fatalf("❌ 注册 get_current_time 工具失败: %v", err)
		}
	}

	var (
		modularEngine *modular.Engine
		geminiEngine  *geminilive.Engine
		registered    []engine.VoiceEngine
	)

	if cfg.Engines.Modular.Enabled {
		transcriber, err := stt.NewTranscriber(cfg.Engines.Modular.STT)
		if err != nil {
			log.Fatalf("❌ 初始化模式 A STT 失败: %v", err)
		}
		agentProv, err := agent.NewProvider(cfg.Engines.Modular.Agent)
		if err != nil {
			log.Fatalf("❌ 初始化模式 A Agent 失败: %v", err)
		}
		synth, err := tts.NewSynthesizer(cfg.Engines.Modular.TTS)
		if err != nil {
			log.Fatalf("❌ 初始化模式 A TTS 失败: %v", err)
		}
		modularEngine = modular.NewEngine(cfg.Engines.Modular, transcriber, agentProv, synth)
		registered = append(registered, modularEngine)
	}

	if cfg.Engines.NativeLive.Enabled {
		geminiEngine = geminilive.NewEngine(cfg.Engines.NativeLive, skillReg)
		registered = append(registered, geminiEngine)
	}

	if len(registered) == 0 {
		log.Fatalf("❌ 未启用任何语音引擎（请在 config.yaml 启用 engines.modular 或 engines.native_live）")
	}

	activeMode := engine.Mode(cfg.Dialog.DefaultMode)
	if activeMode == engine.ModeModular && modularEngine == nil {
		log.Println("⚠️ default_mode=modular 但 engines.modular.enabled=false，自动回退至 native_live")
		activeMode = engine.ModeNativeLive
	}
	if activeMode == engine.ModeNativeLive && geminiEngine == nil {
		log.Println("⚠️ default_mode=native_live 但 engines.native_live.enabled=false，自动回退至 modular")
		activeMode = engine.ModeModular
	}

	initModel := cfg.Engines.NativeLive.Model
	initVoice := cfg.Engines.NativeLive.Speech.Voice
	if activeMode == engine.ModeModular {
		initModel = cfg.Engines.Modular.Agent.Model
		initVoice = cfg.Engines.Modular.TTS.Voice
	}

	telStore, err := telemetry.NewStore(telemetry.Options{
		Enabled:        cfg.Telemetry.Enabled,
		DataDir:        cfg.Telemetry.DataDir,
		MaxRecords:     cfg.Telemetry.MaxDialogRecords,
		MaxBytes:       cfg.Telemetry.MaxDialogBytes,
		CaptureBackend: cfg.Speaker.CaptureBackend,
		Mode:           string(activeMode),
		Model:          initModel,
		Voice:          initVoice,
		IdleTimeoutSec: cfg.Dialog.IdleTimeoutSec,
		LazyConnect:    cfg.Engines.NativeLive.LazyConnect,
	})
	if err != nil {
		log.Fatalf("❌ 初始化遥测存储失败: %v", err)
	}
	liveHub := telemetry.NewLiveHub(0)
	telStore.SetLiveHub(liveHub)

	router := engine.NewRouter(activeMode)
	for _, eng := range registered {
		router.Register(eng)
	}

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
	coordinator.SetLiveHub(liveHub)
	telStore.SetMicCounterProvider(func() (uint64, uint64, uint64) {
		return coordinator.RecChunks.Load(), coordinator.SentAudioChunks.Load(), coordinator.RecDropSpeaking.Load()
	})

	var mediaMgr *media.Manager
	var publishMedia func(media.StatusSnapshot)
	if cfg.Media.Enabled {
		mediaMgr = media.NewManager(cfg.Media, gwServer)
		defer mediaMgr.Close()
		mediaMgr.SetDialogActiveProvider(coordinator.IsDialogActive)
		publishMedia = func(snap media.StatusSnapshot) {
			raw, err := json.Marshal(snap)
			if err != nil {
				return
			}
			telStore.SetMediaSnapshot(raw)
			liveHub.PublishMedia(raw)
		}
		mediaMgr.SetOnStatusChange(publishMedia)
		liveHub.SetMediaProvider(func() json.RawMessage {
			raw, err := json.Marshal(mediaMgr.Status())
			if err != nil {
				return nil
			}
			return raw
		})
		publishMedia(mediaMgr.Status())
		coordinator.SetMediaController(mediaMgr)
		gwServer.RegisterRoute(media.StreamPathPrefix, mediaMgr.StreamHandler())
		if cfg.Skills.Builtin.SpeakerMedia.Enabled {
			if err := skillReg.Register(speakerSkills.NewMediaTool(mediaMgr, cfg.Media.DefaultVolStep)); err != nil {
				log.Fatalf("❌ 注册 speaker_media 工具失败: %v", err)
			}
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	if cfg.Speaker.CaptureBackend == "noop" {
		if eng, err := router.ActiveEngine(); err == nil {
			_ = eng.Activate(ctx, "startup_noop", "")
		}
	}

	var wg sync.WaitGroup
	if cfg.Telemetry.LiveAddr != "" {
		wg.Add(1)
		go func() {
			defer wg.Done()
			telemetry.StartLiveStreamServer(ctx, cfg.Telemetry.LiveAddr, cfg.Telemetry.LiveToken, liveHub, telStore)
		}()
	}
	if mediaMgr != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := media.StartControlServer(ctx, cfg.Media.ControlAddr, cfg.Media.ControlToken, mediaMgr); err != nil {
				log.Printf("❌ Media 控制接口异常退出: %v", err)
			}
		}()
	}
	callbacks := coordinator.EngineCallbacks()
	for _, eng := range registered {
		eng := eng
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := eng.Start(ctx, callbacks); err != nil {
				log.Printf("❌ Engine (%s) exited: %v", eng.Mode(), err)
			}
		}()
	}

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
				if mediaMgr != nil && publishMedia != nil {
					if raw, err := json.Marshal(mediaMgr.Status()); err == nil {
						telStore.SetMediaSnapshot(raw)
					}
				}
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
	if modularEngine != nil {
		go modularEngine.PrewarmFeedback(ctx)
		log.Printf("   模式A(智能): STT=%s | Agent=%s (%s) | TTS=%s (%s)",
			cfg.Engines.Modular.STT.Provider, cfg.Engines.Modular.Agent.Provider, cfg.Engines.Modular.Agent.Model,
			cfg.Engines.Modular.TTS.Provider, cfg.Engines.Modular.TTS.Voice)
	}
	if geminiEngine != nil {
		log.Printf("   模式B(语音): %s (音色: %s, 惰性建连: %v)",
			cfg.Engines.NativeLive.Model, cfg.Engines.NativeLive.Speech.Voice, cfg.Engines.NativeLive.LazyConnect)
	}
	log.Printf("   节流: 1.0x AudioPacer (frame=%dB, preRoll=%dms, tailGuard=%dms)",
		cfg.Speaker.Pacer.FrameBytes, cfg.Speaker.Pacer.PreRollMs, cfg.Speaker.Pacer.TailGuardMs)
	log.Printf("   技能: 已注册 %d 个工具", len(skillReg.List()))
	if mediaMgr != nil {
		log.Printf("   媒体: 已启用 (本机控制=%s, 滚动缓存=%dMB, 播完即删=%v, 自动电台=%v, 响度均衡=%v/%.1fLUFS)",
			cfg.Media.ControlAddr, cfg.Media.CacheMaxMB, cfg.Media.DeleteAfterPlay, cfg.Media.AutoRadio, cfg.Media.NormalizeLoudness, cfg.Media.TargetLUFS)
	}

	wg.Wait()
	log.Println("👋 XiaoAI Voice Hub 已优雅退出")
}
