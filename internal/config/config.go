package config

import (
	"bufio"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	MaxPlayChunkBytes       = 8192
	DefaultKeepaliveSec     = 25
	DefaultKeepaliveTimeout = 10
	DefaultPacerFrameBytes  = 4800
	DefaultPacerPreRollMs   = 600
	DefaultTailGuardMs      = 1200
	DefaultIdleTimeoutSec   = 45
)

type Config struct {
	Server    ServerConfig    `yaml:"server"`
	Auth      AuthConfig      `yaml:"auth"`
	Speaker   SpeakerConfig   `yaml:"speaker"`
	Dialog    DialogConfig    `yaml:"dialog"`
	Engines   EnginesConfig   `yaml:"engines"`
	Skills    SkillsConfig    `yaml:"skills"`
	Media     MediaConfig     `yaml:"media"`
	Telemetry TelemetryConfig `yaml:"telemetry"`
}

type ServerConfig struct {
	Host                   string `yaml:"host"`
	Port                   int    `yaml:"port"`
	WSKeepaliveIntervalSec int    `yaml:"ws_keepalive_interval_sec"`
	WSKeepaliveTimeoutSec  int    `yaml:"ws_keepalive_timeout_sec"`
	PlayChunkMaxBytes      int    `yaml:"play_chunk_max_bytes"`
}

type AuthUser struct {
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}

type AuthConfig struct {
	Users []AuthUser `yaml:"users"`
}

func (c *AuthConfig) RequiresAuth() bool {
	return len(c.Users) > 0
}

func (c *AuthConfig) Validate(username, password string) bool {
	for _, user := range c.Users {
		if user.Username == username && user.Password == password {
			return true
		}
	}
	return false
}

type AudioFormatConfig struct {
	SampleRate    int `yaml:"sample_rate"`
	Channels      int `yaml:"channels"`
	BitsPerSample int `yaml:"bits_per_sample"`
	PeriodSize    int `yaml:"period_size"`
	BufferSize    int `yaml:"buffer_size"`
}

type PacerConfig struct {
	FrameBytes  int `yaml:"frame_bytes"`
	PreRollMs   int `yaml:"pre_roll_ms"`
	TailGuardMs int `yaml:"tail_guard_ms"`
}

type SpeakerConfig struct {
	CaptureBackend string            `yaml:"capture_backend"`
	Greeting       string            `yaml:"greeting"`
	Record         AudioFormatConfig `yaml:"record"`
	Play           AudioFormatConfig `yaml:"play"`
	Pacer          PacerConfig       `yaml:"pacer"`
}

type ModeSwitchConfig struct {
	ToNativeLiveKeywords []string `yaml:"to_native_live_keywords"`
	ToModularKeywords    []string `yaml:"to_modular_keywords"`
	CarryContextTurns    int      `yaml:"carry_context_turns"`
}

type DialogConfig struct {
	DefaultMode      string           `yaml:"default_mode"`
	ResetModeOnSleep bool             `yaml:"reset_mode_on_sleep"`
	IdleTimeoutSec   int              `yaml:"idle_timeout_sec"`
	EndKeywords      []string         `yaml:"end_keywords"`
	ModeSwitch       ModeSwitchConfig `yaml:"mode_switch"`
}

type EnginesConfig struct {
	Modular    ModularEngineConfig    `yaml:"modular"`
	NativeLive NativeLiveEngineConfig `yaml:"native_live"`
}

type STTConfig struct {
	Provider  string `yaml:"provider"`
	Endpoint  string `yaml:"endpoint"`
	APIKey    string `yaml:"api_key"`
	Language  string `yaml:"language"`
	TimeoutMs int    `yaml:"timeout_ms"`
}

type AgentConfig struct {
	Provider        string `yaml:"provider"`
	Endpoint        string `yaml:"endpoint"`
	APIKey          string `yaml:"api_key"`
	Model           string `yaml:"model"`
	SessionKey      string `yaml:"session_key"`
	ReasoningEffort string `yaml:"reasoning_effort"`
	TimeoutSec      int    `yaml:"timeout_sec"`
	SystemPrompt    string `yaml:"system_prompt"`
}

type TTSConfig struct {
	Provider              string `yaml:"provider"`
	Endpoint              string `yaml:"endpoint"`
	APIKey                string `yaml:"api_key"`
	Voice                 string `yaml:"voice"`
	Rate                  string `yaml:"rate"`
	Pitch                 string `yaml:"pitch"`
	ChromiumVersion       string `yaml:"chromium_version"`
	FirstSentenceMinChars int    `yaml:"first_sentence_min_chars"`
	SentenceMaxChars      int    `yaml:"sentence_max_chars"`
}

type ModularEngineConfig struct {
	Enabled bool        `yaml:"enabled"`
	STT     STTConfig   `yaml:"stt"`
	Agent   AgentConfig `yaml:"agent"`
	TTS     TTSConfig   `yaml:"tts"`
}

type SpeechConfig struct {
	Language string `yaml:"language"`
	Voice    string `yaml:"voice"`
}

type VADConfig struct {
	StartSensitivity  string `yaml:"start_sensitivity"`
	EndSensitivity    string `yaml:"end_sensitivity"`
	PrefixPaddingMs   int    `yaml:"prefix_padding_ms"`
	SilenceDurationMs int    `yaml:"silence_duration_ms"`
}

type NativeLiveEngineConfig struct {
	Enabled           bool         `yaml:"enabled"`
	Provider          string       `yaml:"provider"`
	LazyConnect       bool         `yaml:"lazy_connect"`
	Proxy             string       `yaml:"proxy"`
	APIKey            string       `yaml:"api_key"`
	Model             string       `yaml:"model"`
	Speech            SpeechConfig `yaml:"speech"`
	VAD               VADConfig    `yaml:"vad"`
	SystemInstruction string       `yaml:"system_instruction"`
}

type TimeSkillConfig struct {
	Enabled         bool   `yaml:"enabled"`
	DefaultTimezone string `yaml:"default_timezone"`
}

type SpeakerMediaSkillConfig struct {
	Enabled           bool `yaml:"enabled"`
	DefaultVolumeStep int  `yaml:"default_volume_step"`
}

type BuiltinSkillsConfig struct {
	Time         TimeSkillConfig         `yaml:"time"`
	SpeakerMedia SpeakerMediaSkillConfig `yaml:"speaker_media"`
}

type HomeAssistantConfig struct {
	Enabled bool   `yaml:"enabled"`
	URL     string `yaml:"url"`
	Token   string `yaml:"token"`
}

type SmartHomeConfig struct {
	HomeAssistant HomeAssistantConfig `yaml:"home_assistant"`
}

type ServerAgentTarget struct {
	Name     string `yaml:"name"`
	Type     string `yaml:"type"`
	Endpoint string `yaml:"endpoint"`
	Command  string `yaml:"command"`
	Risk     string `yaml:"risk"`
}

type ServerAgentsConfig struct {
	Enabled        bool                `yaml:"enabled"`
	AllowedTargets []ServerAgentTarget `yaml:"allowed_targets"`
}

type SkillsConfig struct {
	MaxResultChars  int                 `yaml:"max_result_chars"`
	ConfirmHighRisk bool                `yaml:"confirm_high_risk"`
	Builtin         BuiltinSkillsConfig `yaml:"builtin"`
	SmartHome       SmartHomeConfig     `yaml:"smart_home"`
	ServerAgents    ServerAgentsConfig  `yaml:"server_agents"`
}

type MediaYtDlpConfig struct {
	Enabled       bool     `yaml:"enabled"`
	Binary        string   `yaml:"binary"`
	FFmpegBinary  string   `yaml:"ffmpeg_binary"`
	SearchSources []string `yaml:"search_sources"`
	CookiesFile   string   `yaml:"cookies_file"`
	Proxy         string   `yaml:"proxy"`
	TimeoutSec    int      `yaml:"timeout_sec"`
}

type MediaExternalHTTPConfig struct {
	Enabled    bool   `yaml:"enabled"`
	BaseURL    string `yaml:"base_url"`
	Token      string `yaml:"token"`
	Sources    string `yaml:"sources"`
	Quality    string `yaml:"quality"`
	TimeoutSec int    `yaml:"timeout_sec"`
}

type MediaConfig struct {
	Enabled           bool                    `yaml:"enabled"`
	PublicBaseURL     string                  `yaml:"public_base_url"`
	ControlAddr       string                  `yaml:"control_addr"`
	ControlToken      string                  `yaml:"control_token"`
	StreamSecret      string                  `yaml:"stream_secret"`
	CacheDir          string                  `yaml:"cache_dir"`
	CacheMaxMB        int                     `yaml:"cache_max_mb"`
	DeleteAfterPlay   bool                    `yaml:"delete_after_play"`
	MaxFileMB         int                     `yaml:"max_file_mb"`
	BitrateKbps       int                     `yaml:"bitrate_kbps"`
	NormalizeLoudness bool                    `yaml:"normalize_loudness"`
	TargetLUFS        float64                 `yaml:"target_lufs"`
	URLTTLSec         int                     `yaml:"url_ttl_sec"`
	AutoRadio         bool                    `yaml:"auto_radio"`
	DuckOnWake        bool                    `yaml:"duck_on_wake"`
	DefaultVolStep    int                     `yaml:"default_volume_step"`
	LocalDirs         []string                `yaml:"local_dirs"`
	YtDlp             MediaYtDlpConfig        `yaml:"ytdlp"`
	ExternalHTTP      MediaExternalHTTPConfig `yaml:"external_http"`
}

type TelemetryConfig struct {
	Enabled          bool   `yaml:"enabled"`
	DataDir          string `yaml:"data_dir"`
	MaxDialogRecords int    `yaml:"max_dialog_records"`
	MaxDialogBytes   int64  `yaml:"max_dialog_bytes"`
	LiveAddr         string `yaml:"live_addr"`
	LiveToken        string `yaml:"live_token"`
}

func Default() *Config {
	return &Config{
		Server: ServerConfig{
			Host:                   "127.0.0.1",
			Port:                   4399,
			WSKeepaliveIntervalSec: DefaultKeepaliveSec,
			WSKeepaliveTimeoutSec:  DefaultKeepaliveTimeout,
			PlayChunkMaxBytes:      MaxPlayChunkBytes,
		},
		Speaker: SpeakerConfig{
			CaptureBackend: "usock",
			Greeting:       "你好，小爱语音中枢已连接",
			Record: AudioFormatConfig{
				SampleRate:    16000,
				Channels:      1,
				BitsPerSample: 16,
				PeriodSize:    360,
				BufferSize:    1440,
			},
			Play: AudioFormatConfig{
				SampleRate:    24000,
				Channels:      1,
				BitsPerSample: 16,
				PeriodSize:    360,
				BufferSize:    1440,
			},
			Pacer: PacerConfig{
				FrameBytes:  DefaultPacerFrameBytes,
				PreRollMs:   DefaultPacerPreRollMs,
				TailGuardMs: DefaultTailGuardMs,
			},
		},
		Dialog: DialogConfig{
			DefaultMode:      "native_live",
			ResetModeOnSleep: true,
			IdleTimeoutSec:   DefaultIdleTimeoutSec,
			EndKeywords: []string{
				"再见", "拜拜", "停止", "结束", "结束对话", "退出对话",
			},
			ModeSwitch: ModeSwitchConfig{
				ToNativeLiveKeywords: []string{
					"切换语音模式", "进入语音模式", "语音模式", "切换英语模式", "进入英语模式",
				},
				ToModularKeywords: []string{
					"切换智能模式", "进入智能模式", "智能模式", "切回智能模式", "切回中文模式",
				},
				CarryContextTurns: 4,
			},
		},
		Engines: EnginesConfig{
			Modular: ModularEngineConfig{
				Enabled: false,
				STT: STTConfig{
					Provider:  "sensevoice_local",
					Endpoint:  "http://127.0.0.1:4401/asr",
					Language:  "auto",
					TimeoutMs: 8000,
				},
				Agent: AgentConfig{
					Provider:   "hermes",
					Endpoint:   "http://127.0.0.1:8642/v1/chat/completions",
					Model:      "hermes-agent",
					SessionKey: "xiaoai-home",
					TimeoutSec: 120,
					SystemPrompt: "你是一个运行在智能音箱上的中文语音助手与个人 Agent 入口。默认时区为北京时间（Asia/Shanghai）。" +
						"回复直接面向语音播报：口语化、自然精炼，严禁输出 Markdown 标记、表格、网址链接或大段原始日志；如果用户让你执行任务，先简明汇报结果要点。",
				},
				TTS: TTSConfig{
					Provider:              "edge_tts",
					Endpoint:              "http://127.0.0.1:4401/tts",
					Voice:                 "zh-CN-XiaoxiaoNeural",
					Rate:                  "+0%",
					Pitch:                 "+0Hz",
					FirstSentenceMinChars: 8,
					SentenceMaxChars:      80,
				},
			},
			NativeLive: NativeLiveEngineConfig{
				Enabled:     true,
				Provider:    "gemini_live",
				LazyConnect: true,
				Model:       "gemini-3.1-flash-live-preview",
				Speech: SpeechConfig{
					Language: "cmn-CN",
					Voice:    "Leda",
				},
				VAD: VADConfig{
					StartSensitivity:  "low",
					EndSensitivity:    "high",
					PrefixPaddingMs:   100,
					SilenceDurationMs: 600,
				},
				SystemInstruction: "你是运行在智能音箱上的语音助手。默认时区为北京时间（Asia/Shanghai），回答时间或日期前必须先调用 get_current_time 工具。",
			},
		},
		Skills: SkillsConfig{
			MaxResultChars:  600,
			ConfirmHighRisk: true,
			Builtin: BuiltinSkillsConfig{
				Time: TimeSkillConfig{
					Enabled:         true,
					DefaultTimezone: "Asia/Shanghai",
				},
			},
		},
		Media: MediaConfig{
			Enabled:           false,
			ControlAddr:       "127.0.0.1:4398",
			CacheDir:          "./data/media_cache",
				CacheMaxMB:        256,
			DeleteAfterPlay:   true,
				MaxFileMB:         150,
			BitrateKbps:       128,
			NormalizeLoudness: true,
			TargetLUFS:        -14.0,
				URLTTLSec:         14400,
			AutoRadio:         true,
			DuckOnWake:        true,
			DefaultVolStep:    10,
			YtDlp: MediaYtDlpConfig{
				Enabled:       true,
				Binary:        "yt-dlp",
				FFmpegBinary:  "ffmpeg",
				SearchSources: []string{"youtube", "soundcloud", "bilibili"},
				TimeoutSec:    60,
			},
			ExternalHTTP: MediaExternalHTTPConfig{
				Enabled:    false,
				BaseURL:    "http://127.0.0.1:9527",
				Sources:    "wy,kw",
				Quality:    "128k",
				TimeoutSec: 10,
			},
		},
		Telemetry: TelemetryConfig{
			Enabled:          true,
			DataDir:          "./data",
			MaxDialogRecords: 2000,
			MaxDialogBytes:   5 * 1024 * 1024,
		},
	}
}

var envVarPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// ExpandEnv replaces ${VAR_NAME} placeholders using the supplied lookup function.
func ExpandEnv(raw string, lookup func(string) (string, bool)) string {
	return envVarPattern.ReplaceAllStringFunc(raw, func(match string) string {
		sub := envVarPattern.FindStringSubmatch(match)
		if len(sub) != 2 {
			return match
		}
		if val, ok := lookup(sub[1]); ok {
			return val
		}
		return ""
	})
}

// LoadDotEnv loads KEY=VALUE pairs from a .env file without overriding already-set environment variables.
func LoadDotEnv(path string) error {
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		idx := strings.IndexByte(line, '=')
		if idx <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		val := strings.TrimSpace(line[idx+1:])
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		if _, exists := os.LookupEnv(key); !exists {
			_ = os.Setenv(key, val)
		}
	}
	return scanner.Err()
}

func Load(path string) (*Config, error) {
	// Auto-load optional .env next to the config file without overriding shell env.
	_ = LoadDotEnv(filepath.Join(filepath.Dir(path), ".env"))

	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}
	return Parse(data, os.LookupEnv)
}

func Parse(data []byte, lookup func(string) (string, bool)) (*Config, error) {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	expanded := ExpandEnv(string(data), lookup)

	cfg := Default()
	if err := yaml.Unmarshal([]byte(expanded), cfg); err != nil {
		return nil, fmt.Errorf("parse config yaml: %w", err)
	}

	if err := cfg.NormalizeAndValidate(lookup); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (c *Config) NormalizeAndValidate(lookup func(string) (string, bool)) error {
	if lookup == nil {
		lookup = os.LookupEnv
	}
	if c.Server.Host == "" {
		c.Server.Host = "127.0.0.1"
	}
	if c.Server.Port <= 0 || c.Server.Port > 65535 {
		return fmt.Errorf("invalid server.port: %d", c.Server.Port)
	}
	if c.Server.WSKeepaliveIntervalSec <= 0 {
		c.Server.WSKeepaliveIntervalSec = DefaultKeepaliveSec
	}
	if c.Server.WSKeepaliveTimeoutSec <= 0 {
		c.Server.WSKeepaliveTimeoutSec = DefaultKeepaliveTimeout
	}
	if c.Server.PlayChunkMaxBytes <= 0 {
		c.Server.PlayChunkMaxBytes = MaxPlayChunkBytes
	}
	if c.Server.PlayChunkMaxBytes > MaxPlayChunkBytes {
		return fmt.Errorf("server.play_chunk_max_bytes (%d) exceeds protocol hard limit (%d)", c.Server.PlayChunkMaxBytes, MaxPlayChunkBytes)
	}

	backend := strings.TrimSpace(c.Speaker.CaptureBackend)
	if backend == "" {
		backend = "usock"
	}
	if backend != "usock" && backend != "noop" {
		return fmt.Errorf("invalid speaker.capture_backend %q (must be usock or noop)", backend)
	}
	c.Speaker.CaptureBackend = backend

	if c.Speaker.Pacer.FrameBytes <= 0 {
		c.Speaker.Pacer.FrameBytes = DefaultPacerFrameBytes
	}
	if c.Speaker.Pacer.PreRollMs < 0 {
		c.Speaker.Pacer.PreRollMs = DefaultPacerPreRollMs
	}
	if c.Speaker.Pacer.TailGuardMs < 0 {
		c.Speaker.Pacer.TailGuardMs = DefaultTailGuardMs
	}
	if c.Dialog.IdleTimeoutSec <= 0 {
		c.Dialog.IdleTimeoutSec = DefaultIdleTimeoutSec
	}
	if len(c.Dialog.EndKeywords) == 0 {
		c.Dialog.EndKeywords = Default().Dialog.EndKeywords
	}
	if len(c.Dialog.ModeSwitch.ToNativeLiveKeywords) == 0 {
		c.Dialog.ModeSwitch.ToNativeLiveKeywords = Default().Dialog.ModeSwitch.ToNativeLiveKeywords
	}
	if len(c.Dialog.ModeSwitch.ToModularKeywords) == 0 {
		c.Dialog.ModeSwitch.ToModularKeywords = Default().Dialog.ModeSwitch.ToModularKeywords
	}
	if c.Dialog.ModeSwitch.CarryContextTurns < 0 {
		c.Dialog.ModeSwitch.CarryContextTurns = 0
	}
	if c.Dialog.DefaultMode == "" {
		c.Dialog.DefaultMode = "native_live"
	}
	if c.Dialog.DefaultMode != "modular" && c.Dialog.DefaultMode != "native_live" {
		return fmt.Errorf("invalid dialog.default_mode %q (must be modular or native_live)", c.Dialog.DefaultMode)
	}
	if c.Engines.Modular.STT.Provider == "" {
		c.Engines.Modular.STT.Provider = "sensevoice_local"
	}
	if c.Engines.Modular.STT.Endpoint == "" {
		c.Engines.Modular.STT.Endpoint = "http://127.0.0.1:4401/asr"
	}
	if c.Engines.Modular.STT.Language == "" {
		c.Engines.Modular.STT.Language = "auto"
	}
	if c.Engines.Modular.STT.TimeoutMs <= 0 {
		c.Engines.Modular.STT.TimeoutMs = 8000
	}
	if c.Engines.Modular.Agent.Provider == "" {
		c.Engines.Modular.Agent.Provider = "hermes"
	}
	if c.Engines.Modular.Agent.Endpoint == "" {
		c.Engines.Modular.Agent.Endpoint = "http://127.0.0.1:8642/v1/chat/completions"
	}
	if c.Engines.Modular.Agent.Model == "" {
		c.Engines.Modular.Agent.Model = "hermes-agent"
	}
	if c.Engines.Modular.Agent.SessionKey == "" {
		c.Engines.Modular.Agent.SessionKey = "xiaoai-home"
	}
	if c.Engines.Modular.Agent.TimeoutSec <= 0 {
		c.Engines.Modular.Agent.TimeoutSec = 45
	}
	if c.Engines.Modular.Agent.APIKey == "" {
		if envKey, ok := lookup("AGENT_API_KEY"); ok && envKey != "" {
			c.Engines.Modular.Agent.APIKey = envKey
		}
	}
	if c.Engines.Modular.TTS.Provider == "" {
		c.Engines.Modular.TTS.Provider = "edge_tts"
	}
	if c.Engines.Modular.TTS.Voice == "" {
		c.Engines.Modular.TTS.Voice = "zh-CN-XiaoxiaoNeural"
	}
	if c.Engines.Modular.TTS.Rate == "" {
		c.Engines.Modular.TTS.Rate = "+0%"
	}
	if c.Engines.Modular.TTS.Pitch == "" {
		c.Engines.Modular.TTS.Pitch = "+0Hz"
	}
	if c.Engines.Modular.TTS.FirstSentenceMinChars <= 0 {
		c.Engines.Modular.TTS.FirstSentenceMinChars = 8
	}
	if c.Engines.Modular.TTS.SentenceMaxChars <= 0 {
		c.Engines.Modular.TTS.SentenceMaxChars = 80
	}
	if c.Engines.NativeLive.APIKey == "" {
		if envKey, ok := lookup("GEMINI_API_KEY"); ok && envKey != "" {
			c.Engines.NativeLive.APIKey = envKey
		}
	}
	if c.Skills.MaxResultChars <= 0 {
		c.Skills.MaxResultChars = 600
	}
	if c.Skills.Builtin.Time.DefaultTimezone == "" {
		c.Skills.Builtin.Time.DefaultTimezone = "Asia/Shanghai"
	}
	if err := c.normalizeMedia(lookup); err != nil {
		return err
	}
	if c.Telemetry.DataDir == "" {
		c.Telemetry.DataDir = "./data"
	}
	if c.Telemetry.MaxDialogRecords <= 0 {
		c.Telemetry.MaxDialogRecords = 2000
	}
	if c.Telemetry.MaxDialogBytes <= 0 {
		c.Telemetry.MaxDialogBytes = 5 * 1024 * 1024
	}
	if strings.TrimSpace(c.Telemetry.LiveAddr) == "" {
		if val, ok := lookup("XIAOAI_LIVE_ADDR"); ok {
			c.Telemetry.LiveAddr = strings.TrimSpace(val)
		}
	}
	if strings.TrimSpace(c.Telemetry.LiveToken) == "" {
		if val, ok := lookup("XIAOAI_LIVE_TOKEN"); ok {
			c.Telemetry.LiveToken = strings.TrimSpace(val)
		}
	}

	// Filter out auth users with empty password so template placeholders don't silently open blank passwords.
	for _, user := range c.Auth.Users {
		if strings.TrimSpace(user.Username) == "" || strings.TrimSpace(user.Password) == "" {
			return fmt.Errorf("auth.users entries must have non-empty username and password (check ${XIAOAI_WS_PASSWORD})")
		}
	}
	return nil
}

func (c *Config) normalizeMedia(lookup func(string) (string, bool)) error {
	m := &c.Media
	if strings.TrimSpace(m.PublicBaseURL) == "" {
		if val, ok := lookup("XIAOAI_MEDIA_PUBLIC_URL"); ok {
			m.PublicBaseURL = strings.TrimSpace(val)
		}
	}
	m.PublicBaseURL = strings.TrimRight(strings.TrimSpace(m.PublicBaseURL), "/")
	if strings.TrimSpace(m.ControlAddr) == "" {
		m.ControlAddr = "127.0.0.1:4398"
	}
	if strings.TrimSpace(m.ControlToken) == "" {
		if val, ok := lookup("XIAOAI_MEDIA_CONTROL_TOKEN"); ok {
			m.ControlToken = strings.TrimSpace(val)
		}
	}
	if strings.TrimSpace(m.StreamSecret) == "" {
		if val, ok := lookup("XIAOAI_MEDIA_STREAM_SECRET"); ok {
			m.StreamSecret = strings.TrimSpace(val)
		}
	}
	if strings.TrimSpace(m.CacheDir) == "" {
		m.CacheDir = "./data/media_cache"
	}
	if m.CacheMaxMB < 0 {
		m.CacheMaxMB = 256
	}
	if m.MaxFileMB <= 0 {
		m.MaxFileMB = 150
	}
	if m.BitrateKbps <= 0 {
		m.BitrateKbps = 128
	}
	if m.TargetLUFS == 0 {
		m.TargetLUFS = -14.0
	}
	if m.TargetLUFS < -24.0 {
		m.TargetLUFS = -24.0
	}
	if m.TargetLUFS > -6.0 {
		m.TargetLUFS = -6.0
	}
	if m.URLTTLSec <= 0 {
		m.URLTTLSec = 14400
	}
	if m.DefaultVolStep <= 0 {
		if c.Skills.Builtin.SpeakerMedia.DefaultVolumeStep > 0 {
			m.DefaultVolStep = c.Skills.Builtin.SpeakerMedia.DefaultVolumeStep
		} else {
			m.DefaultVolStep = 10
		}
	}
	if strings.TrimSpace(m.YtDlp.Binary) == "" {
		m.YtDlp.Binary = "yt-dlp"
	}
	if strings.TrimSpace(m.YtDlp.FFmpegBinary) == "" {
		m.YtDlp.FFmpegBinary = "ffmpeg"
	}
	if len(m.YtDlp.SearchSources) == 0 {
		m.YtDlp.SearchSources = []string{"youtube", "soundcloud", "bilibili"}
	}
	if m.YtDlp.TimeoutSec <= 0 {
		m.YtDlp.TimeoutSec = 60
	}
	if strings.TrimSpace(m.ExternalHTTP.BaseURL) == "" {
		m.ExternalHTTP.BaseURL = "http://127.0.0.1:9527"
	}
	m.ExternalHTTP.BaseURL = strings.TrimRight(strings.TrimSpace(m.ExternalHTTP.BaseURL), "/")
	if strings.TrimSpace(m.ExternalHTTP.Sources) == "" {
		m.ExternalHTTP.Sources = "wy,kw"
	}
	if strings.TrimSpace(m.ExternalHTTP.Quality) == "" {
		m.ExternalHTTP.Quality = "128k"
	}
	if m.ExternalHTTP.TimeoutSec <= 0 {
		m.ExternalHTTP.TimeoutSec = 10
	}

	if !m.Enabled {
		return nil
	}
	if m.PublicBaseURL != "" {
		parsed, err := url.Parse(m.PublicBaseURL)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return fmt.Errorf("invalid media.public_base_url %q (must be http(s)://host)", m.PublicBaseURL)
		}
	}
	if err := validateLoopbackAddr(m.ControlAddr); err != nil {
		return fmt.Errorf("invalid media.control_addr %q: %w", m.ControlAddr, err)
	}
	return nil
}

func validateLoopbackAddr(addr string) error {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return fmt.Errorf("must be host:port (%w)", err)
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("control API must bind to loopback only (127.0.0.1 / ::1 / localhost), got %q", host)
	}
	return nil
}
