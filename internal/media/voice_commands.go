package media

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var (
	volumeNumberRe = regexp.MustCompile(`(\d{1,3})`)
)

func (m *Manager) scheduleDeferredAction(fn func(context.Context)) {
	m.mu.Lock()
	m.actedInVoiceTurn = true
	m.deferred = nil
	m.deferredAction = fn
	m.updatedAt = m.nowFunc()
	m.mu.Unlock()
}

// HandleVoiceControl intercepts high-frequency playback commands locally with zero LLM latency.
// Returns (spokenReply, shouldSleepAfterReply, handled).
func (m *Manager) HandleVoiceControl(ctx context.Context, userText string) (string, bool, bool) {
	compact := compactVoiceText(userText)
	if compact == "" {
		return "", false, false
	}

	active := m.IsMediaSessionActive()

	switch {
	case matchesAnyPhrase(compact, []string{"下一首", "切歌", "换一首", "换首歌", "跳过这首", "下一曲", "下一集"}) ||
		(active && matchesExactAny(compact, []string{"跳过", "换歌", "切下一首"})):
		if !active {
			return "", false, false
		}
		m.scheduleDeferredAction(func(runCtx context.Context) {
			if _, err := m.Next(runCtx); err != nil {
				log.Printf("⚠️ [Media] 语音切下一首失败: %v", err)
			}
		})
		return "好的，下一首。", true, true

	case matchesAnyPhrase(compact, []string{"上一首", "上一曲", "上一集", "返回上一首", "重听上一首"}):
		if !active {
			return "", false, false
		}
		m.scheduleDeferredAction(func(runCtx context.Context) {
			if _, err := m.Prev(runCtx); err != nil {
				log.Printf("⚠️ [Media] 语音切上一首失败: %v", err)
			}
		})
		return "好的，上一首。", true, true

	case active && matchesAnyPhrase(compact, []string{"重播这首", "重新播放这首", "从头播放", "再听一遍"}):
		m.scheduleDeferredAction(func(runCtx context.Context) {
			if _, err := m.ReplayCurrent(runCtx); err != nil {
				log.Printf("⚠️ [Media] 语音重播失败: %v", err)
			}
		})
		return "好的，重新播放这首歌。", true, true

	case matchesAnyPhrase(compact, []string{"现在放的什么歌", "现在放什么歌", "这首歌叫什么", "这是什么歌", "当前播放", "正在放什么", "歌名是什么"}) ||
		(active && matchesExactAny(compact, []string{"什么歌", "哪首歌", "放的啥", "啥歌"})):
		st := m.Status()
		if st.Current == nil {
			return "现在没有在播放音乐。", false, true
		}
		return fmt.Sprintf("现在正在播放，%s。", st.Current.DisplayName()), active, true

	case matchesAnyPhrase(compact, []string{"暂停播放", "暂停音乐", "音乐暂停"}) ||
		(active && matchesExactAny(compact, []string{"暂停", "暂停一下", "先暂停"})):
		if _, err := m.Pause(ctx); err != nil {
			log.Printf("⚠️ [Media] 语音暂停失败: %v", err)
			return "暂停失败，请稍后再试。", false, true
		}
		return "好的，已暂停。", true, true

	case matchesAnyPhrase(compact, []string{"继续播放", "恢复播放", "接着播放", "继续听歌"}) ||
		(active && matchesExactAny(compact, []string{"继续", "接着放", "继续放", "继续听"})):
		if !active {
			return "", false, false
		}
		m.scheduleDeferredAction(func(runCtx context.Context) {
			if _, err := m.Resume(runCtx); err != nil {
				log.Printf("⚠️ [Media] 语音恢复播放失败: %v", err)
			}
		})
		return "好的，继续播放。", true, true

	case matchesAnyPhrase(compact, []string{"停止播放", "停止音乐", "关掉音乐", "关闭音乐", "别放了", "不要放了", "别唱了", "不要唱了", "关闭播放器", "退出播放", "结束播放"}) ||
		(active && matchesExactAny(compact, []string{"停止", "停", "停一下", "停下来", "关掉", "关闭"})):
		if _, err := m.Stop(ctx); err != nil {
			log.Printf("⚠️ [Media] 语音停止失败: %v", err)
			return "停止播放失败。", false, true
		}
		return "好的，已停止播放。", true, true

	case matchesAnyPhrase(compact, []string{"单曲循环"}):
		_, _ = m.SetPlayMode(ModeRepeatOne)
		return "好的，已切换为单曲循环。", active, true

	case matchesAnyPhrase(compact, []string{"列表循环", "全部循环"}):
		_, _ = m.SetPlayMode(ModeRepeatAll)
		return "好的，已切换为列表循环。", active, true

	case matchesAnyPhrase(compact, []string{"顺序播放"}):
		_, _ = m.SetPlayMode(ModeSequence)
		return "好的，已切换为顺序播放。", active, true

	case matchesAnyPhrase(compact, []string{"随机播放"}):
		_, _ = m.SetPlayMode(ModeShuffle)
		return "好的，已切换为随机播放。", active, true
	}

	if vol, ok := parseExplicitVolumeCommand(compact, active); ok {
		status, err := m.SetVolume(ctx, vol)
		if err != nil {
			log.Printf("⚠️ [Media] 设置音量失败: %v", err)
			return "音量调节失败。", false, true
		}
		return fmt.Sprintf("好的，音量已调到百分之%d。", status.Volume), active, true
	}

	step := m.cfg.DefaultVolStep
	if step <= 0 {
		step = 10
	}
	if matchesAnyPhrase(compact, []string{
		"大声点", "声音大点", "声音大一点", "声音大些", "声音再大点", "大一点声",
		"音量大点", "音量大一点", "调大音量", "音量调大", "调大声音", "声音调大", "音量加",
	}) {
		status, err := m.AdjustVolume(ctx, step)
		if err != nil {
			log.Printf("⚠️ [Media] 调大音量失败: %v", err)
			return "音量调节失败。", false, true
		}
		return fmt.Sprintf("好的，音量已调到百分之%d。", status.Volume), active, true
	}
	if matchesAnyPhrase(compact, []string{
		"小声点", "声音小点", "声音小一点", "声音小些", "声音再小点", "小一点声",
		"音量小点", "音量小一点", "调小音量", "音量调小", "调小声音", "声音调小", "音量减",
	}) {
		status, err := m.AdjustVolume(ctx, -step)
		if err != nil {
			log.Printf("⚠️ [Media] 调小音量失败: %v", err)
			return "音量调节失败。", false, true
		}
		return fmt.Sprintf("好的，音量已调到百分之%d。", status.Volume), active, true
	}

	return "", false, false
}

func compactVoiceText(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func matchesExactAny(compact string, candidates []string) bool {
	for _, c := range candidates {
		if compact == c {
			return true
		}
	}
	return false
}

func matchesAnyPhrase(compact string, candidates []string) bool {
	for _, c := range candidates {
		if compact == c || strings.Contains(compact, c) {
			return true
		}
	}
	return false
}

func parseExplicitVolumeCommand(compact string, active bool) (int, bool) {
	if !strings.Contains(compact, "音量") && !strings.Contains(compact, "声音") {
		return 0, false
	}
	hasAction := strings.Contains(compact, "调到") || strings.Contains(compact, "设为") || strings.Contains(compact, "设置") || strings.Contains(compact, "开到") || strings.Contains(compact, "调成")
	if !hasAction && !active {
		return 0, false
	}
	if match := volumeNumberRe.FindStringSubmatch(compact); len(match) == 2 {
		val, err := strconv.Atoi(match[1])
		if err == nil {
			if val < 0 {
				val = 0
			}
			if val > 100 {
				val = 100
			}
			return val, true
		}
	}
	if val, ok := parseSimpleChinesePercent(compact); ok {
		return val, true
	}
	return 0, false
}

func parseSimpleChinesePercent(compact string) (int, bool) {
	if strings.Contains(compact, "一百") {
		return 100, true
	}
	digits := map[rune]int{
		'零': 0, '一': 1, '二': 2, '两': 2, '三': 3, '四': 4,
		'五': 5, '六': 6, '七': 7, '八': 8, '九': 9,
	}
	runes := []rune(compact)
	for idx, r := range runes {
		if r == '十' {
			tens := 1
			if idx > 0 {
				if d, ok := digits[runes[idx-1]]; ok && d > 0 {
					tens = d
				}
			}
			ones := 0
			if idx+1 < len(runes) {
				if d, ok := digits[runes[idx+1]]; ok {
					ones = d
				}
			}
			return tens*10 + ones, true
		}
	}
	for _, pair := range []struct {
		word string
		val  int
	}{
		{"零", 0}, {"五", 5},
	} {
		if strings.Contains(compact, pair.word) {
			return pair.val, true
		}
	}
	return 0, false
}
