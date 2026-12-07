package tts

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/javaGe/xiaoai-voice-hub/internal/config"
)

const (
	edgeTrustedClientToken = "6A5AA1D4EAFF4E9FB37E23D68491D6F4"
	defaultChromiumVersion = "143.0.3650.75"
	edgeWSEndpoint         = "wss://speech.platform.bing.com/consumer/speech/synthesize/readaloud/edge/v1"
	windowsEpochOffsetSec  = 11644473600
)

type EdgeSynthesizer struct {
	voice           string
	rate            string
	pitch           string
	chromiumVersion string
}

func NewEdgeSynthesizer(cfg config.TTSConfig) *EdgeSynthesizer {
	voice := strings.TrimSpace(cfg.Voice)
	if voice == "" {
		voice = "zh-CN-XiaoxiaoNeural"
	}
	rate := strings.TrimSpace(cfg.Rate)
	if rate == "" {
		rate = "+0%"
	}
	pitch := strings.TrimSpace(cfg.Pitch)
	if pitch == "" {
		pitch = "+0Hz"
	}
	ver := strings.TrimSpace(cfg.ChromiumVersion)
	if ver == "" {
		ver = defaultChromiumVersion
	}
	return &EdgeSynthesizer{
		voice:           voice,
		rate:            rate,
		pitch:           pitch,
		chromiumVersion: ver,
	}
}

// GenerateSecMSGEC computes Microsoft's 5-minute quantized SHA-256 anti-abuse token.
func GenerateSecMSGEC(now time.Time) string {
	secs := float64(now.UTC().Unix()) + float64(windowsEpochOffsetSec)
	secs -= float64(int64(secs) % 300)
	ticks := int64(secs) * 10000000
	raw := fmt.Sprintf("%d%s", ticks, edgeTrustedClientToken)
	sum := sha256.Sum256([]byte(raw))
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

func randomMUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return strings.ToUpper(hex.EncodeToString(b[:]))
}

func escapeXML(text string) string {
	replacer := strings.NewReplacer(
		"&", "&amp;",
		"<", "&lt;",
		">", "&gt;",
		"\"", "&quot;",
		"'", "&apos;",
	)
	return replacer.Replace(text)
}

func (e *EdgeSynthesizer) Synthesize(ctx context.Context, text string, onPCM24k func([]byte)) error {
	cleaned := strings.TrimSpace(text)
	if cleaned == "" {
		return nil
	}

	connID := strings.ReplaceAll(uuid.NewString(), "-", "")
	secMSGEC := GenerateSecMSGEC(time.Now())
	secVersion := "1-" + e.chromiumVersion
	majorVer := strings.Split(e.chromiumVersion, ".")[0]

	wsURL := fmt.Sprintf(
		"%s?TrustedClientToken=%s&ConnectionId=%s&Sec-MS-GEC=%s&Sec-MS-GEC-Version=%s",
		edgeWSEndpoint, edgeTrustedClientToken, connID, secMSGEC, secVersion,
	)

	headers := http.Header{}
	headers.Set("Origin", "chrome-extension://jdiccldimpdaibmpdkjnbmckianbfold")
	headers.Set("User-Agent", fmt.Sprintf(
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/%s.0.0.0 Safari/537.36 Edg/%s.0.0.0",
		majorVer, majorVer,
	))
	headers.Set("Accept-Encoding", "gzip, deflate, br")
	headers.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	headers.Set("Cookie", "muid="+randomMUID()+";")

	dialCtx, cancelDial := context.WithTimeout(ctx, 10*time.Second)
	defer cancelDial()

	conn, resp, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
		HTTPHeader: headers,
	})
	if err != nil {
		if resp != nil {
			return fmt.Errorf("edge-tts dial failed (http %d): %w", resp.StatusCode, err)
		}
		return fmt.Errorf("edge-tts dial failed: %w", err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(1 << 20)

	timestamp := time.Now().UTC().Format("Mon Jan 02 2006 15:04:05 GMT+0000 (Coordinated Universal Time)")
	configMsg := fmt.Sprintf(
		"X-Timestamp:%s\r\nContent-Type:application/json; charset=utf-8\r\nPath:speech.config\r\n\r\n"+
			`{"context":{"synthesis":{"audio":{"metadataoptions":{"sentenceBoundaryEnabled":"false","wordBoundaryEnabled":"false"},"outputFormat":"audio-24khz-48kbitrate-mono-mp3"}}}}`+"\r\n",
		timestamp,
	)
	if err := conn.Write(ctx, websocket.MessageText, []byte(configMsg)); err != nil {
		return fmt.Errorf("edge-tts write speech.config: %w", err)
	}

	reqID := strings.ReplaceAll(uuid.NewString(), "-", "")
	ssml := fmt.Sprintf(
		"<speak version='1.0' xmlns='http://www.w3.org/2001/10/synthesis' xml:lang='zh-CN'>"+
			"<voice name='%s'><prosody pitch='%s' rate='%s' volume='+0%%'>%s</prosody></voice></speak>",
		escapeXML(e.voice), escapeXML(e.pitch), escapeXML(e.rate), escapeXML(cleaned),
	)
	ssmlMsg := fmt.Sprintf(
		"X-RequestId:%s\r\nContent-Type:application/ssml+xml\r\nX-Timestamp:%sZ\r\nPath:ssml\r\n\r\n%s",
		reqID, timestamp, ssml,
	)
	if err := conn.Write(ctx, websocket.MessageText, []byte(ssmlMsg)); err != nil {
		return fmt.Errorf("edge-tts write ssml: %w", err)
	}

	var mp3Buf bytes.Buffer
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		msgType, payload, err := conn.Read(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("edge-tts read: %w", err)
		}
		switch msgType {
		case websocket.MessageText:
			if strings.Contains(string(payload), "Path:turn.end") {
				if mp3Buf.Len() == 0 {
					return fmt.Errorf("edge-tts returned empty audio")
				}
				return DecodeMP3ToPCM24kMono(ctx, mp3Buf.Bytes(), onPCM24k)
			}
		case websocket.MessageBinary:
			if len(payload) < 2 {
				continue
			}
			headerLen := int(binary.BigEndian.Uint16(payload[0:2]))
			audioStart := 2 + headerLen
			if audioStart >= len(payload) {
				continue
			}
			headerStr := string(payload[2:audioStart])
			if strings.Contains(headerStr, "Path:audio") {
				mp3Buf.Write(payload[audioStart:])
			}
		}
	}
}
