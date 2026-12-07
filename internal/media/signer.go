package media

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"time"
)

type StreamSigner struct {
	secret []byte
}

func NewStreamSigner(secret string) *StreamSigner {
	key := []byte(secret)
	if len(key) == 0 {
		key = make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			key = []byte(fmt.Sprintf("xiaoai-ephemeral-%d", time.Now().UnixNano()))
		}
	}
	return &StreamSigner{secret: key}
}

func (s *StreamSigner) Sign(trackID string, expiresUnix int64) string {
	mac := hmac.New(sha256.New, s.secret)
	mac.Write([]byte(trackID))
	mac.Write([]byte{':'})
	mac.Write([]byte(strconv.FormatInt(expiresUnix, 10)))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *StreamSigner) Verify(trackID, sig string, expiresUnix int64, now time.Time) bool {
	if trackID == "" || sig == "" || expiresUnix <= 0 {
		return false
	}
	if now.Unix() > expiresUnix {
		return false
	}
	expected := s.Sign(trackID, expiresUnix)
	return hmac.Equal([]byte(sig), []byte(expected))
}
