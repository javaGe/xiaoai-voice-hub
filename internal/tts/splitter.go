package tts

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	fencedCodeBlockRe = regexp.MustCompile("(?s)```.*?```")
	markdownLinkRe    = regexp.MustCompile(`\[([^\]]+)\]\((https?://[^)\s]+)\)`)
	bareURLRe         = regexp.MustCompile(`https?://\S+`)
	parenDomainRe     = regexp.MustCompile(`[\(（]\s*(?:[a-zA-Z0-9-]+\.)+[a-zA-Z]{2,}(?:/[^\s\)）]*)?\s*[\)）]`)
	inlineCodeRe      = regexp.MustCompile("`([^`]+)`")
	htmlTagRe         = regexp.MustCompile(`<[^>]+>`)
	headingPrefixRe   = regexp.MustCompile(`(?m)^\s*#{1,6}\s+`)
	listPrefixRe      = regexp.MustCompile(`(?m)^\s*(?:[-*+•]|>\s*|\d+[.)、])\s+`)
	multiSpaceRe      = regexp.MustCompile(`[ \t\r\n]+`)
)

// SanitizeForSpeech strips Markdown formatting, code blocks, and URLs so TTS speaks natural prose.
func SanitizeForSpeech(raw string) string {
	text := fencedCodeBlockRe.ReplaceAllString(raw, " ")
	text = markdownLinkRe.ReplaceAllString(text, "$1")
	text = bareURLRe.ReplaceAllString(text, " ")
	text = parenDomainRe.ReplaceAllString(text, "")
	text = inlineCodeRe.ReplaceAllString(text, "$1")
	text = htmlTagRe.ReplaceAllString(text, " ")
	text = headingPrefixRe.ReplaceAllString(text, "")
	text = listPrefixRe.ReplaceAllString(text, "")

	replacer := strings.NewReplacer(
		"**", "",
		"__", "",
		"~~", "",
		"*", "",
		"`", "",
		"|", " ",
	)
	text = replacer.Replace(text)
	text = multiSpaceRe.ReplaceAllString(text, " ")
	return strings.TrimSpace(text)
}

func hasSpeakableContent(text string) bool {
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return true
		}
	}
	return false
}

// SentenceSplitter incrementally segments streaming LLM deltas into low-latency speakable sentences.
type SentenceSplitter struct {
	firstMinChars int
	maxChars      int
	firstEmitted  bool
	inCodeBlock   bool
	pending       string
}

func NewSentenceSplitter(firstMinChars, maxChars int) *SentenceSplitter {
	if firstMinChars <= 0 {
		firstMinChars = 8
	}
	if maxChars <= 0 {
		maxChars = 80
	}
	if maxChars < firstMinChars {
		maxChars = firstMinChars
	}
	return &SentenceSplitter{
		firstMinChars: firstMinChars,
		maxChars:      maxChars,
	}
}

func (s *SentenceSplitter) Push(delta string) []string {
	if delta == "" {
		return nil
	}
	s.pending += delta
	var out []string

	for {
		if s.inCodeBlock {
			idx := strings.Index(s.pending, "```")
			if idx < 0 {
				if len(s.pending) > 2 {
					s.pending = s.pending[len(s.pending)-2:]
				}
				break
			}
			s.pending = s.pending[idx+3:]
			s.inCodeBlock = false
			continue
		}

		if idx := strings.Index(s.pending, "```"); idx >= 0 {
			before := s.pending[:idx]
			s.pending = s.pending[idx+3:]
			s.inCodeBlock = true
			if cleaned := SanitizeForSpeech(before); hasSpeakableContent(cleaned) {
				out = append(out, cleaned)
				s.firstEmitted = true
			}
			continue
		}

		// Hold trailing partial backticks so a split ``` fence across deltas is detected cleanly.
		searchable := s.pending
		heldTail := ""
		if strings.HasSuffix(searchable, "``") {
			heldTail = "``"
			searchable = searchable[:len(searchable)-2]
		} else if strings.HasSuffix(searchable, "`") {
			heldTail = "`"
			searchable = searchable[:len(searchable)-1]
		}

		cutIdx := s.findSplitIndex(searchable)
		if cutIdx <= 0 {
			break
		}

		chunk := searchable[:cutIdx]
		s.pending = searchable[cutIdx:] + heldTail
		if cleaned := SanitizeForSpeech(chunk); hasSpeakableContent(cleaned) {
			out = append(out, cleaned)
			s.firstEmitted = true
		}
	}
	return out
}

func (s *SentenceSplitter) Flush() string {
	if s.inCodeBlock {
		s.pending = ""
		s.inCodeBlock = false
		return ""
	}
	rem := s.pending
	s.pending = ""
	cleaned := SanitizeForSpeech(rem)
	if !hasSpeakableContent(cleaned) {
		return ""
	}
	s.firstEmitted = true
	return cleaned
}

func (s *SentenceSplitter) findSplitIndex(text string) int {
	runeCount := 0
	lastSoftIdx := -1
	maxCutIdx := -1
	parenDepth := 0
	bracketDepth := 0

	runes := []rune(text)
	byteOffsets := make([]int, len(runes)+1)
	offset := 0
	for idx, r := range runes {
		byteOffsets[idx] = offset
		offset += utf8.RuneLen(r)
	}
	byteOffsets[len(runes)] = offset

	for idx, r := range runes {
		runeCount++
		nextByte := byteOffsets[idx+1]

		switch r {
		case '(', '（':
			parenDepth++
		case ')', '）':
			if parenDepth > 0 {
				parenDepth--
			}
		case '[':
			bracketDepth++
		case ']':
			if bracketDepth > 0 {
				bracketDepth--
			}
		case '\n':
			parenDepth = 0
			bracketDepth = 0
		}

		insideEnclosed := parenDepth > 0 || bracketDepth > 0
		if insideEnclosed {
			continue
		}

		if isStrongSentenceEnd(runes, idx) {
			if s.firstEmitted || runeCount >= s.firstMinChars || r == '\n' {
				return nextByte
			}
		}
		if isSoftPause(r) {
			lastSoftIdx = nextByte
			if !s.firstEmitted && runeCount >= s.firstMinChars {
				return nextByte
			}
		}
		if runeCount == s.maxChars {
			maxCutIdx = nextByte
		}
	}

	hardMax := s.maxChars * 6
	if hardMax < 512 {
		hardMax = 512
	}
	if (parenDepth > 0 || bracketDepth > 0) && runeCount < hardMax {
		return -1
	}

	if runeCount >= s.maxChars {
		if lastSoftIdx > 0 {
			return lastSoftIdx
		}
		if maxCutIdx > 0 {
			return maxCutIdx
		}
		return len(text)
	}
	return -1
}

func isStrongSentenceEnd(runes []rune, idx int) bool {
	r := runes[idx]
	switch r {
	case '。', '！', '？', '；', '\n', '!', '?', ';':
		return true
	case '.':
		// Avoid splitting decimal numbers (3.14) or domain/version tokens (v1.62.2).
		var prev, next rune
		if idx > 0 {
			prev = runes[idx-1]
		}
		if idx+1 < len(runes) {
			next = runes[idx+1]
		}
		if unicode.IsDigit(prev) && unicode.IsDigit(next) {
			return false
		}
		if (unicode.IsLetter(prev) || unicode.IsDigit(prev)) && (unicode.IsLetter(next) || unicode.IsDigit(next)) {
			return false
		}
		return true
	default:
		return false
	}
}

func isSoftPause(r rune) bool {
	switch r {
	case '，', '、', ',', '：', ':':
		return true
	default:
		return false
	}
}
