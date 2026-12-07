package media

import (
	"math"
	"testing"
)

func TestSelectBestSearchEntry(t *testing.T) {
	entries := []ytdlpEntry{
		{ID: "comp0000001", Title: "周杰伦 晴天 1小时循环 经典合集", Channel: "Music Mix", Duration: 3600},
		{ID: "cov00000002", Title: "晴天 翻唱 Cover 吉他弹唱", Channel: "Random", Duration: 240},
		{ID: "kar00000003", Title: "晴天 KTV 伴奏 Karaoke", Channel: "KTV", Duration: 260},
		{ID: "off00000004", Title: "周杰倫 Jay Chou【晴天 Sunny Day】-Official Music Video", Channel: "周杰倫 Jay Chou", Duration: 319},
		{ID: "top00000005", Title: "晴天", Channel: "Jay Chou - Topic", Duration: 269},
	}

	chosen := selectBestSearchEntry(entries, "周杰伦 晴天")
	if chosen.ID != "off00000004" && chosen.ID != "top00000005" {
		t.Fatalf("expected official or topic entry, got %+v", chosen)
	}

	// When user explicitly asks for a compilation/story, long duration must not be penalized away.
	storyEntries := []ytdlpEntry{
		{ID: "short000001", Title: "睡前故事 片段", Channel: "Demo", Duration: 30},
		{ID: "long0000002", Title: "经典睡前故事 合集 1小时", Channel: "Story Official", Duration: 3600},
	}
	chosenStory := selectBestSearchEntry(storyEntries, "睡前故事 合集")
	if chosenStory.ID != "long0000002" {
		t.Fatalf("expected long compilation when requested, got %+v", chosenStory)
	}

	// Podcast queries should prefer full episodes over short clips/highlights.
	podcastEntries := []ytdlpEntry{
		{ID: "clip0000001", Title: "Lex Fridman Podcast Clip: AI Future Highlight", Channel: "Lex Clips", Duration: 95},
		{ID: "short000002", Title: "Lex Fridman #shorts", Channel: "Random Shorts", Duration: 40},
		{ID: "full0000003", Title: "Lex Fridman Podcast #450 - Full Episode", Channel: "Lex Fridman", Duration: 7200},
	}
	chosenPodcast := selectBestSearchEntry(podcastEntries, "Lex Fridman podcast full episode")
	if chosenPodcast.ID != "full0000003" {
		t.Fatalf("expected full podcast episode, got %+v", chosenPodcast)
	}

	bbcEntries := []ytdlpEntry{
		{ID: "bbcclip0001", Title: "BBC 6 Minute English Preview Clip", Channel: "Random", Duration: 70},
		{ID: "bbcfull0002", Title: "AI in Everyday Life - 6 Minute English", Channel: "BBC Learning English", Duration: 375},
	}
	chosenBBC := selectBestSearchEntry(bbcEntries, "BBC 6 Minute English podcast")
	if chosenBBC.ID != "bbcfull0002" {
		t.Fatalf("expected full BBC 6 Minute English episode, got %+v", chosenBBC)
	}
}

func TestEncodeProfileForDuration(t *testing.T) {
	ch, br, longSpeech := encodeProfileForDuration(128, 240)
	if ch != 2 || br != 128 || longSpeech {
		t.Fatalf("expected stereo 128k for 4m track, got ch=%d br=%d long=%v", ch, br, longSpeech)
	}

	ch, br, longSpeech = encodeProfileForDuration(128, 900)
	if ch != 2 || br != 128 || longSpeech {
		t.Fatalf("expected stereo 128k at 15m boundary, got ch=%d br=%d long=%v", ch, br, longSpeech)
	}

	ch, br, longSpeech = encodeProfileForDuration(128, 3600)
	if ch != 1 || br != 64 || !longSpeech {
		t.Fatalf("expected mono 64k for 60m podcast, got ch=%d br=%d long=%v", ch, br, longSpeech)
	}

	ch, br, longSpeech = encodeProfileForDuration(48, 3600)
	if ch != 1 || br != 48 || !longSpeech {
		t.Fatalf("expected mono 48k when base bitrate < 64k, got ch=%d br=%d long=%v", ch, br, longSpeech)
	}
}

func TestParseIntegratedLUFSAndGainClamp(t *testing.T) {
	sampleStderr := `
[Parsed_ebur128_0 @ 0x123] Summary:

  Integrated loudness:
    I:         -18.7 LUFS
    Threshold: -29.0 LUFS

  Loudness range:
    LRA:         6.2 LU
`
	lufs, err := parseIntegratedLUFS(sampleStderr)
	if err != nil {
		t.Fatalf("parseIntegratedLUFS failed: %v", err)
	}
	if math.Abs(lufs-(-18.7)) > 0.01 {
		t.Fatalf("expected -18.7 LUFS, got %.2f", lufs)
	}

	if g := computeLoudnessGainDB(-18.7, -14.0); math.Abs(g-4.7) > 0.01 {
		t.Fatalf("expected +4.7dB gain, got %.2f", g)
	}
	if g := computeLoudnessGainDB(-40.0, -14.0); g != maxLoudnessGainDB {
		t.Fatalf("expected clamped max gain %.1f, got %.2f", maxLoudnessGainDB, g)
	}
	if g := computeLoudnessGainDB(-1.0, -14.0); g != minLoudnessGainDB {
		t.Fatalf("expected clamped min gain %.1f, got %.2f", minLoudnessGainDB, g)
	}
}

func TestExtractYouTubeVideoIDAndParseSpeakerPlayStatus(t *testing.T) {
	cases := map[string]string{
		"https://www.youtube.com/watch?v=DYptgVvkVLQ":         "DYptgVvkVLQ",
		"https://music.youtube.com/watch?v=DYptgVvkVLQ&t=10s": "DYptgVvkVLQ",
		"https://youtu.be/DYptgVvkVLQ":                        "DYptgVvkVLQ",
		"https://www.bilibili.com/video/BV1234567890":         "",
	}
	for raw, want := range cases {
		if got := extractYouTubeVideoID(raw); got != want {
			t.Fatalf("extractYouTubeVideoID(%q) = %q, want %q", raw, got, want)
		}
	}

	st := ParseSpeakerPlayStatus(`{"info":"{\"status\":1,\"volume\":38}"}`)
	if st.Status != "playing" || !st.HasVolume || st.Volume != 38 {
		t.Fatalf("unexpected parsed speaker state: %+v", st)
	}
}
