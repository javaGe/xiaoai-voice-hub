package speaker

import (
	"context"
	"fmt"
	"strings"

	"github.com/javaGe/xiaoai-voice-hub/internal/media"
	"github.com/javaGe/xiaoai-voice-hub/internal/skills"
)

type MediaTool struct {
	manager     *media.Manager
	volumeStep  int
}

func NewMediaTool(manager *media.Manager, defaultVolumeStep int) *MediaTool {
	if defaultVolumeStep <= 0 {
		defaultVolumeStep = 10
	}
	return &MediaTool{
		manager:    manager,
		volumeStep: defaultVolumeStep,
	}
}

func (t *MediaTool) Name() string { return "speaker_media" }

func (t *MediaTool) Description() string {
	return "控制小爱音箱播放音乐或有声故事，支持按歌名/歌手搜索播放、批量播放歌单（自动连播下一首）、暂停、继续、停止、切歌、音量调节与播放模式切换。"
}

func (t *MediaTool) ParametersSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"action": map[string]any{
				"type":        "string",
				"description": "操作类型：play（播放单曲，可附带 seed_tracks 自动续播）、play_list（播放歌单）、pause、resume、stop、next、prev、set_volume、volume_up、volume_down、set_mode、status。",
			},
			"query": map[string]any{
				"type":        "string",
				"description": "歌曲名、歌手名或故事名称（action=play 时必填）。",
			},
			"mode": map[string]any{
				"type":        "string",
				"description": "action=play 时的入队方式：play_now（默认立即播放）、play_next（插播到下一首）、enqueue（加入队列尾部）；action=set_mode 时为 sequence / repeat_one / repeat_all / shuffle。",
			},
			"tracks": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "action=play_list 时的歌曲名称列表。",
			},
			"seed_tracks": map[string]any{
				"type":        "array",
				"items":       map[string]any{"type": "string"},
				"description": "action=play 时可选的 5~8 首相似风格推荐歌名，用于在点播歌曲播完后自动续播。",
			},
			"volume": map[string]any{
				"type":        "integer",
				"description": "action=set_volume 时的目标音量（0~100）。",
			},
		},
		"required": []string{"action"},
	}
}

func (t *MediaTool) Risk() skills.RiskLevel { return skills.RiskSafe }

func (t *MediaTool) Execute(ctx context.Context, args map[string]any) (map[string]any, error) {
	if t.manager == nil {
		return nil, fmt.Errorf("media manager is not enabled")
	}
	action, _ := args["action"].(string)
	action = strings.ToLower(strings.TrimSpace(action))

	var (
		status media.StatusSnapshot
		err    error
	)
	switch action {
	case "play":
		query, _ := args["query"].(string)
		mode, _ := args["mode"].(string)
		seeds := toStringSlice(args["seed_tracks"])
		status, err = t.manager.Play(ctx, media.PlayRequest{
			Query:      query,
			Mode:       mode,
			SeedTracks: seeds,
			Defer:      true,
		})
	case "play_list":
		tracks := toStringSlice(args["tracks"])
		status, err = t.manager.PlayList(ctx, media.PlayListRequest{
			Tracks: tracks,
			Defer:  true,
		})
	case "pause":
		status, err = t.manager.Pause(ctx)
	case "resume":
		status, err = t.manager.Resume(ctx)
	case "stop":
		status, err = t.manager.Stop(ctx)
	case "next":
		status, err = t.manager.Next(ctx)
	case "prev":
		status, err = t.manager.Prev(ctx)
	case "set_volume":
		vol, ok := toInt(args["volume"])
		if !ok {
			return nil, fmt.Errorf("volume integer (0-100) is required")
		}
		status, err = t.manager.SetVolume(ctx, vol)
	case "volume_up":
		status, err = t.manager.AdjustVolume(ctx, t.volumeStep)
	case "volume_down":
		status, err = t.manager.AdjustVolume(ctx, -t.volumeStep)
	case "set_mode":
		mode, _ := args["mode"].(string)
		status, err = t.manager.SetPlayMode(media.PlayMode(strings.TrimSpace(mode)))
	case "status":
		status = t.manager.Status()
	default:
		return nil, fmt.Errorf("unsupported speaker_media action %q", action)
	}
	if err != nil {
		return nil, err
	}

	result := map[string]any{
		"action":           action,
		"state":            string(status.State),
		"play_mode":        string(status.PlayMode),
		"volume":           status.Volume,
		"user_queue_count": status.UserQueueCount,
		"auto_queue_count": status.AutoQueueCount,
		"deferred_start":   status.DeferredStart,
	}
	if status.Current != nil {
		result["current_track"] = status.Current.DisplayName()
	}
	if len(status.Upcoming) > 0 {
		result["upcoming"] = status.Upcoming
	}
	return result, nil
}

func toStringSlice(raw any) []string {
	switch v := raw.(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	default:
		return nil
	}
}

func toInt(raw any) (int, bool) {
	switch v := raw.(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case float64:
		return int(v), true
	default:
		return 0, false
	}
}
