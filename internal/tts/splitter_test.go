package tts

import (
	"reflect"
	"testing"
)

func TestSanitizeForSpeech(t *testing.T) {
	raw := "## 今日摘要\n- **重点**：查看 [官方文档](https://example.com/docs) 与 `config.yaml`\n```go\nfmt.Println(\"hi\")\n```\n详情见 https://example.org/test"
	got := SanitizeForSpeech(raw)
	want := "今日摘要 重点：查看 官方文档 与 config.yaml 详情见"
	if got != want {
		t.Fatalf("SanitizeForSpeech mismatch:\n got: %q\nwant: %q", got, want)
	}
}

func TestSanitizeForSpeechStripsParentheticalDomains(t *testing.T) {
	raw := "可以看麦瑞克绝影一代，京东参考价约一千六百元。(dir.jd.com) 美国可以看 Schwinn IC4（schwinnfitness.com/ic4），性价比不错（推荐磁控款）。"
	got := SanitizeForSpeech(raw)
	want := "可以看麦瑞克绝影一代，京东参考价约一千六百元。 美国可以看 Schwinn IC4，性价比不错（推荐磁控款）。"
	if got != want {
		t.Fatalf("parenthetical domain stripping mismatch:\n got: %q\nwant: %q", got, want)
	}
}

func TestSentenceSplitterFirstSentenceAndMixedPunctuation(t *testing.T) {
	sp := NewSentenceSplitter(8, 40)
	var got []string
	deltas := []string{
		"好的，今天北京天气晴朗，",
		"气温大约 23.5 度。",
		"Version v1.62.2 works great! ",
		"要不要我帮你设个提醒？",
	}
	for _, d := range deltas {
		got = append(got, sp.Push(d)...)
	}
	if tail := sp.Flush(); tail != "" {
		got = append(got, tail)
	}

	want := []string{
		"好的，今天北京天气晴朗，",
		"气温大约 23.5 度。",
		"Version v1.62.2 works great!",
		"要不要我帮你设个提醒？",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SentenceSplitter mismatch:\n got: %#v\nwant: %#v", got, want)
	}
}

func TestSentenceSplitterSkipsStreamingCodeBlocks(t *testing.T) {
	sp := NewSentenceSplitter(4, 60)
	var got []string
	deltas := []string{
		"请看这段示例：",
		"`",
		"``python\nprint('secret')\n``",
		"`\n这样就可以了。",
	}
	for _, d := range deltas {
		got = append(got, sp.Push(d)...)
	}
	if tail := sp.Flush(); tail != "" {
		got = append(got, tail)
	}

	want := []string{
		"请看这段示例：",
		"这样就可以了。",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("code block stripping mismatch:\n got: %#v\nwant: %#v", got, want)
	}
}

func TestSentenceSplitterStripsLongStreamingMarkdownCitationLinks(t *testing.T) {
	sp := NewSentenceSplitter(8, 80)
	var got []string
	full := "天问二号昨天首次对目标小行星实施采样，并成功获取样品。 ([kandian.sina.cn](https://kandian.sina.cn/article_1893892941_70e2834d020025fab.html?utm_source=openai))\n\n再看国内。新版人才目录昨天发布。"
	runes := []rune(full)
	for i := 0; i < len(runes); i += 5 {
		end := i + 5
		if end > len(runes) {
			end = len(runes)
		}
		got = append(got, sp.Push(string(runes[i:end]))...)
	}
	if tail := sp.Flush(); tail != "" {
		got = append(got, tail)
	}

	want := []string{
		"天问二号昨天首次对目标小行星实施采样，",
		"并成功获取样品。",
		"再看国内。",
		"新版人才目录昨天发布。",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("streaming markdown citation link stripping mismatch:\n got: %#v\nwant: %#v", got, want)
	}
}
