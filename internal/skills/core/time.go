package core

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/xiaoai-voice-hub/xiaoai-voice-hub/internal/skills"
)

var chineseWeekdays = [...]string{"星期日", "星期一", "星期二", "星期三", "星期四", "星期五", "星期六"}

type CurrentTimeTool struct {
	defaultTZ string
	nowFunc   func() time.Time
}

func NewCurrentTimeTool(defaultTZ string) *CurrentTimeTool {
	if strings.TrimSpace(defaultTZ) == "" {
		defaultTZ = "Asia/Shanghai"
	}
	return &CurrentTimeTool{
		defaultTZ: defaultTZ,
		nowFunc:   time.Now,
	}
}

func (t *CurrentTimeTool) Name() string { return "get_current_time" }

func (t *CurrentTimeTool) Description() string {
	return "获取当前实时的准确日期、星期与时间。凡是回答现在几点、今天几号、星期几、距离某个时间还有多久等涉及当前时间的问题时，必须先调用此工具获取准确时间，不要猜测或自行换算。"
}

func (t *CurrentTimeTool) ParametersSchema() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"timezone": map[string]any{
				"type":        "string",
				"description": fmt.Sprintf("可选 IANA 时区名（如 Asia/Shanghai、America/New_York），留空默认使用 %s。", t.defaultTZ),
			},
		},
	}
}

func (t *CurrentTimeTool) Risk() skills.RiskLevel { return skills.RiskSafe }

func (t *CurrentTimeTool) Execute(_ context.Context, args map[string]any) (map[string]any, error) {
	tzName := t.defaultTZ
	if args != nil {
		if raw, ok := args["timezone"].(string); ok && strings.TrimSpace(raw) != "" {
			tzName = strings.TrimSpace(raw)
		}
	}

	loc, err := loadTimezone(tzName)
	if err != nil {
		return nil, fmt.Errorf("invalid timezone %q: %w", tzName, err)
	}

	now := t.nowFunc().In(loc)
	weekday := chineseWeekdays[now.Weekday()]
	spoken := formatChinesePeriodHour(now.Hour(), now.Minute())
	dateStr := fmt.Sprintf("%d年%d月%d日", now.Year(), int(now.Month()), now.Day())
	time24 := now.Format("15:04:05")
	offset := now.Format("-07:00")

	label := tzName
	if tzName == "Asia/Shanghai" {
		label = "北京时间"
	}
	fullText := fmt.Sprintf("%s %s %s %s（%s，UTC%s）", label, dateStr, weekday, spoken, time24, offset)

	return map[string]any{
		"timezone":    tzName,
		"utc_offset":  offset,
		"date":        dateStr,
		"weekday":     weekday,
		"time_24h":    time24,
		"spoken_time": spoken,
		"full_text":   fullText,
	}, nil
}

func loadTimezone(tzName string) (*time.Location, error) {
	loc, err := time.LoadLocation(tzName)
	if err == nil {
		return loc, nil
	}
	if tzName == "Asia/Shanghai" {
		return time.FixedZone("CST", 8*3600), nil
	}
	return nil, err
}

func formatChinesePeriodHour(hour, minute int) string {
	var period string
	var displayHour int
	switch {
	case hour == 0:
		period = "凌晨"
		displayHour = 12
	case hour < 5:
		period = "凌晨"
		displayHour = hour
	case hour < 9:
		period = "早上"
		displayHour = hour
	case hour < 12:
		period = "上午"
		displayHour = hour
	case hour == 12:
		period = "中午"
		displayHour = 12
	case hour < 18:
		period = "下午"
		displayHour = hour - 12
	default:
		period = "晚上"
		displayHour = hour - 12
	}
	if minute == 0 {
		return fmt.Sprintf("%s%d点整", period, displayHour)
	}
	return fmt.Sprintf("%s%d点%02d分", period, displayHour, minute)
}
