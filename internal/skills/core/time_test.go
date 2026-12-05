package core

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestCurrentTimeToolBeijingConversion(t *testing.T) {
	tool := NewCurrentTimeTool("Asia/Shanghai")
	// 2026-12-05 09:31:00 UTC == 2026-12-05 17:31:00 CST (Saturday)
	tool.nowFunc = func() time.Time {
		return time.Date(2026, 12, 5, 9, 31, 0, 0, time.UTC)
	}

	res, err := tool.Execute(context.Background(), nil)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if res["spoken_time"] != "下午5点31分" {
		t.Fatalf("unexpected spoken_time: %v", res["spoken_time"])
	}
	if res["weekday"] != "星期六" {
		t.Fatalf("unexpected weekday: %v", res["weekday"])
	}
	if !strings.Contains(res["full_text"].(string), "北京时间") {
		t.Fatalf("expected 北京时间 in full_text, got %v", res["full_text"])
	}
}
