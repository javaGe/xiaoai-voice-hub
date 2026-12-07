package media

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

type SpeakerCommander struct {
	bridge SpeakerBridge
}

func NewSpeakerCommander(bridge SpeakerBridge) *SpeakerCommander {
	return &SpeakerCommander{bridge: bridge}
}

func ValidateSafeMediaURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("media url is empty")
	}
	if len(trimmed) > 2048 {
		return fmt.Errorf("media url too long")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return fmt.Errorf("parse media url: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("unsupported media url scheme %q", parsed.Scheme)
	}
	if parsed.Host == "" {
		return fmt.Errorf("media url missing host")
	}
	if strings.Contains(trimmed, "&&") {
		return fmt.Errorf("media url contains disallowed sequence &&")
	}
	for i := 0; i < len(trimmed); i++ {
		ch := trimmed[i]
		if ch <= 0x20 || ch >= 0x7f {
			return fmt.Errorf("media url contains non-printable or whitespace char")
		}
		switch ch {
		case '\'', '"', '\\', ';', '|', '$', '`', '(', ')', '<', '>', '{', '}':
			return fmt.Errorf("media url contains disallowed shell/json char %q", ch)
		}
	}
	return nil
}

func (c *SpeakerCommander) run(ctx context.Context, cmd string) (string, error) {
	if c == nil || c.bridge == nil {
		return "", fmt.Errorf("speaker bridge not configured")
	}
	resp, err := c.bridge.RunShell(ctx, cmd)
	if err != nil {
		return "", err
	}
	if resp.Data == nil {
		return "", nil
	}
	var shellOut struct {
		Stdout   string `json:"stdout"`
		Stderr   string `json:"stderr"`
		ExitCode int    `json:"exit_code"`
	}
	if err := json.Unmarshal(*resp.Data, &shellOut); err == nil {
		if shellOut.Stdout != "" {
			return shellOut.Stdout, nil
		}
	}
	return string(*resp.Data), nil
}

func (c *SpeakerCommander) PlayURL(ctx context.Context, mediaURL string) error {
	if err := ValidateSafeMediaURL(mediaURL); err != nil {
		return err
	}
	cmd := fmt.Sprintf(`ubus -t 5 call mediaplayer player_play_url '{"url":"%s","type":1}'`, mediaURL)
	_, err := c.run(ctx, cmd)
	return err
}

func (c *SpeakerCommander) Pause(ctx context.Context) error {
	_, err := c.run(ctx, "mphelper pause")
	return err
}

func (c *SpeakerCommander) Resume(ctx context.Context) error {
	_, err := c.run(ctx, "mphelper play")
	return err
}

func (c *SpeakerCommander) DuckStart(ctx context.Context) error {
	_, err := c.run(ctx, `ubus -t 2 call mediaplayer player_wakeup '{"action":"start"}'`)
	return err
}

func (c *SpeakerCommander) DuckStop(ctx context.Context) error {
	_, err := c.run(ctx, `ubus -t 2 call mediaplayer player_wakeup '{"action":"stop"}'`)
	return err
}

func (c *SpeakerCommander) SetVolume(ctx context.Context, volume int) error {
	if volume < 0 {
		volume = 0
	}
	if volume > 100 {
		volume = 100
	}
	cmd := fmt.Sprintf(`ubus -t 2 call mediaplayer player_set_volume '{"volume":%d}'`, volume)
	_, err := c.run(ctx, cmd)
	return err
}

type SpeakerPlayStatus struct {
	Status    string
	Volume    int
	HasVolume bool
}

func (c *SpeakerCommander) QuerySpeakerState(ctx context.Context) (SpeakerPlayStatus, error) {
	out, err := c.run(ctx, `ubus -t 2 call mediaplayer player_get_play_status '{}'`)
	if err != nil {
		return SpeakerPlayStatus{Status: "unknown"}, err
	}
	return ParseSpeakerPlayStatus(out), nil
}

func (c *SpeakerCommander) QueryPlayStatus(ctx context.Context) (string, error) {
	st, err := c.QuerySpeakerState(ctx)
	if err != nil {
		return "unknown", err
	}
	return st.Status, nil
}

func ParsePlayStatusOutput(raw string) string {
	return ParseSpeakerPlayStatus(raw).Status
}

func ParseSpeakerPlayStatus(raw string) SpeakerPlayStatus {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return SpeakerPlayStatus{Status: "unknown"}
	}
	result := SpeakerPlayStatus{Status: "unknown"}
	var outer struct {
		Info   string `json:"info"`
		Status *int   `json:"status"`
		Volume *int   `json:"volume"`
	}
	if err := json.Unmarshal([]byte(trimmed), &outer); err == nil {
		if outer.Volume != nil && *outer.Volume >= 0 && *outer.Volume <= 100 {
			result.Volume = *outer.Volume
			result.HasVolume = true
		}
		if outer.Status != nil {
			result.Status = statusIntToString(*outer.Status)
			return result
		}
		if outer.Info != "" {
			var inner struct {
				Status *int `json:"status"`
				Volume *int `json:"volume"`
			}
			if err := json.Unmarshal([]byte(outer.Info), &inner); err == nil {
				if inner.Volume != nil && *inner.Volume >= 0 && *inner.Volume <= 100 {
					result.Volume = *inner.Volume
					result.HasVolume = true
				}
				if inner.Status != nil {
					result.Status = statusIntToString(*inner.Status)
					return result
				}
			}
		}
	}

	lower := strings.ToLower(trimmed)
	switch {
	case strings.Contains(lower, `"status":1`), strings.Contains(lower, "playing"):
		result.Status = "playing"
	case strings.Contains(lower, `"status":2`), strings.Contains(lower, "paused"):
		result.Status = "paused"
	case strings.Contains(lower, `"status":0`), strings.Contains(lower, "idle"), strings.Contains(lower, "stopped"):
		result.Status = "idle"
	}
	return result
}

func statusIntToString(code int) string {
	switch code {
	case 1:
		return "playing"
	case 2:
		return "paused"
	case 0:
		return "idle"
	default:
		return "unknown"
	}
}
