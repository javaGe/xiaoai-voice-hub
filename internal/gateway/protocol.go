package gateway

import (
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
)

const ProtocolVersion = "xiaoai-voice-hub/0.1.0"

// AppMessage is the top-level tagged envelope for open-xiaoai WebSocket text frames.
// Wire format: {"Request": {...}} | {"Response": {...}} | {"Event": {...}} | {"Stream": {...}}
type AppMessage struct {
	Request  *Request  `json:"Request,omitempty"`
	Response *Response `json:"Response,omitempty"`
	Event    *Event    `json:"Event,omitempty"`
	Stream   *Stream   `json:"Stream,omitempty"`
}

type Request struct {
	ID      string           `json:"id"`
	Command string           `json:"command"`
	Payload *json.RawMessage `json:"payload,omitempty"`
}

type Response struct {
	ID   string           `json:"id"`
	Code *int             `json:"code,omitempty"`
	Msg  *string          `json:"msg,omitempty"`
	Data *json.RawMessage `json:"data,omitempty"`
}

type Event struct {
	ID    string           `json:"id"`
	Event string           `json:"event"`
	Data  *json.RawMessage `json:"data,omitempty"`
}

// Stream is JSON-serialized inside WebSocket binary frames for tag="record" and tag="play".
type Stream struct {
	ID    string           `json:"id"`
	Tag   string           `json:"tag"`
	Bytes []byte           `json:"bytes"`
	Data  *json.RawMessage `json:"data,omitempty"`
}

// AudioConfig matches open-xiaoai's start_recording and start_play RPC payload.
type AudioConfig struct {
	Backend       string `json:"backend,omitempty"`
	PCM           string `json:"pcm"`
	Channels      int    `json:"channels"`
	BitsPerSample int    `json:"bits_per_sample"`
	SampleRate    int    `json:"sample_rate"`
	PeriodSize    int    `json:"period_size"`
	BufferSize    int    `json:"buffer_size"`
}

// SpeechEventPayload is the data field of Event{event: "speech"}.
type SpeechEventPayload struct {
	Type   string `json:"type"`
	TurnID int    `json:"turn_id,omitempty"`
}

func NewRequest(command string, payload any) (Request, error) {
	req := Request{
		ID:      uuid.NewString(),
		Command: command,
	}
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return Request{}, fmt.Errorf("marshal payload for %q: %w", command, err)
		}
		raw := json.RawMessage(encoded)
		req.Payload = &raw
	}
	return req, nil
}

func NewStream(tag string, data []byte) Stream {
	return Stream{
		ID:    uuid.NewString(),
		Tag:   tag,
		Bytes: data,
	}
}

func MarshalRequest(req Request) ([]byte, error) {
	return json.Marshal(AppMessage{Request: &req})
}

func MarshalResponse(resp Response) ([]byte, error) {
	return json.Marshal(AppMessage{Response: &resp})
}

func ParseTextMessage(data []byte) (*AppMessage, error) {
	var msg AppMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		return nil, fmt.Errorf("parse text message: %w", err)
	}
	return &msg, nil
}

func ParseStreamMessage(data []byte) (*Stream, error) {
	var stream Stream
	if err := json.Unmarshal(data, &stream); err != nil {
		return nil, fmt.Errorf("parse stream message: %w", err)
	}
	return &stream, nil
}
