package config

import (
	"bufio"
	"fmt"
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
	Language  string `yaml:"language"`
	TimeoutMs int    `yaml:"timeout_ms"`
}

type AgentConfig struct {
	Provider     string `yaml:"provider"`
	Endpoint     string `yaml:"endpoint"`
	APIKey       string `yaml:"api_key"`
	Model        string `yaml:"model"`
	SessionKey   string `yaml:"session_key"`
	TimeoutSec   int    `yaml:"timeout_sec"`
	SystemPrompt string `yaml:"system_prompt"`
}

type TTSConfig struct {
	Provider              string `yaml:"provider"`
	Voice                 string `yaml:"voice"`
	Rate                  string `yaml:"rate"`
	Pitch                 string `yaml:"pitch"`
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

type TelemetryConfig struct {
	Enabled          bool   `yaml:"enabled"`
	DataDir          string `yaml:"data_dir"`
	MaxDialogRecords int    `yaml:"max_dialog_records"`
	MaxDialogBytes   int64  `yaml:"max_dialog_bytes"`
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
		},
		Engines: EnginesConfig{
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
	if c.Dialog.DefaultMode == "" {
		c.Dialog.DefaultMode = "native_live"
	}
	if c.Dialog.DefaultMode != "modular" && c.Dialog.DefaultMode != "native_live" {
		return fmt.Errorf("invalid dialog.default_mode %q (must be modular or native_live)", c.Dialog.DefaultMode)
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
	if c.Telemetry.DataDir == "" {
		c.Telemetry.DataDir = "./data"
	}
	if c.Telemetry.MaxDialogRecords <= 0 {
		c.Telemetry.MaxDialogRecords = 2000
	}
	if c.Telemetry.MaxDialogBytes <= 0 {
		c.Telemetry.MaxDialogBytes = 5 * 1024 * 1024
	}

	// Filter out auth users with empty password so template placeholders don't silently open blank passwords.
	for _, user := range c.Auth.Users {
		if strings.TrimSpace(user.Username) == "" || strings.TrimSpace(user.Password) == "" {
			return fmt.Errorf("auth.users entries must have non-empty username and password (check ${XIAOAI_WS_PASSWORD})")
		}
	}
	return nil
}
