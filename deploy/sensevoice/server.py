#!/usr/bin/env python3
"""Local-only SenseVoice (sherpa-onnx) ASR + optional Edge-TTS HTTP sidecar.

Endpoints:
  GET  /health  -> {"ok": true, "asr_ready": true}
  POST /asr     -> multipart "file" (WAV) or raw 16kHz S16LE PCM -> {"text": "...", "ms": 180}
  POST /tts     -> JSON {"text", "voice", "rate", "pitch"} -> audio/mpeg (24kHz mono MP3)
"""

import asyncio
import email.parser
import email.policy
import io
import json
import logging
import os
import threading
import time
import wave
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import numpy as np
import sherpa_onnx

try:
    import edge_tts
except ImportError:
    edge_tts = None

logging.basicConfig(
    level=logging.INFO,
    format="%(asctime)s %(levelname)s %(message)s",
)
logger = logging.getLogger("sensevoice-sidecar")


class ASREngine:
    def __init__(self, model_dir: str, num_threads: int = 2) -> None:
        model_path = Path(model_dir)
        onnx_path = model_path / "model.int8.onnx"
        if not onnx_path.exists():
            onnx_path = model_path / "model.onnx"
        tokens_path = model_path / "tokens.txt"
        if not onnx_path.exists() or not tokens_path.exists():
            raise FileNotFoundError(
                f"SenseVoice model files missing in {model_dir} (need model.int8.onnx/model.onnx and tokens.txt)"
            )

        logger.info("Loading SenseVoice model from %s (threads=%d)...", onnx_path, num_threads)
        self._recognizer = sherpa_onnx.OfflineRecognizer.from_sense_voice(
            model=str(onnx_path),
            tokens=str(tokens_path),
            num_threads=num_threads,
            use_itn=True,
            debug=False,
        )
        self._lock = threading.Lock()
        logger.info("SenseVoice model loaded successfully.")

    def transcribe_pcm16k(self, samples: np.ndarray, sample_rate: int = 16000) -> str:
        if samples.size == 0:
            return ""
        with self._lock:
            stream = self._recognizer.create_stream()
            stream.accept_waveform(sample_rate, samples)
            self._recognizer.decode_stream(stream)
            return (stream.result.text or "").strip()


def decode_audio_bytes(raw: bytes) -> tuple[np.ndarray, int]:
    if len(raw) >= 12 and raw[:4] == b"RIFF" and raw[8:12] == b"WAVE":
        with wave.open(io.BytesIO(raw), "rb") as wf:
            channels = wf.getnchannels()
            sample_rate = wf.getframerate()
            sampwidth = wf.getsampwidth()
            frames = wf.readframes(wf.getnframes())
        if sampwidth != 2:
            raise ValueError(f"unsupported WAV sample width: {sampwidth * 8}-bit")
        pcm = np.frombuffer(frames, dtype=np.int16).astype(np.float32) / 32768.0
        if channels > 1:
            pcm = pcm.reshape(-1, channels).mean(axis=1)
        return pcm, sample_rate

    aligned = len(raw) - (len(raw) % 2)
    pcm = np.frombuffer(raw[:aligned], dtype=np.int16).astype(np.float32) / 32768.0
    return pcm, 16000


def extract_multipart_file(content_type: str, body: bytes) -> bytes:
    header_bytes = f"Content-Type: {content_type}\r\nMIME-Version: 1.0\r\n\r\n".encode("utf-8")
    msg = email.parser.BytesParser(policy=email.policy.default).parsebytes(header_bytes + body)
    if msg.is_multipart():
        for part in msg.iter_parts():
            if part.get_param("name", header="content-disposition") == "file":
                return part.get_payload(decode=True) or b""
    return b""


async def synthesize_edge_mp3(text: str, voice: str, rate: str, pitch: str) -> bytes:
    if edge_tts is None:
        raise RuntimeError("edge-tts package is not installed")
    communicate = edge_tts.Communicate(
        text=text,
        voice=voice or "zh-CN-XiaoxiaoNeural",
        rate=rate or "+0%",
        pitch=pitch or "+0Hz",
    )
    chunks = []
    async for item in communicate.stream():
        if item.get("type") == "audio":
            chunks.append(item["data"])
    return b"".join(chunks)


def make_handler(asr_engine: ASREngine):
    class Handler(BaseHTTPRequestHandler):
        def log_message(self, fmt: str, *args) -> None:
            logger.info("%s - %s", self.address_string(), fmt % args)

        def _send_json(self, code: int, payload: dict) -> None:
            data = json.dumps(payload, ensure_ascii=False).encode("utf-8")
            self.send_response(code)
            self.send_header("Content-Type", "application/json; charset=utf-8")
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            self.wfile.write(data)

        def do_GET(self) -> None:
            if self.path == "/health":
                self._send_json(200, {"ok": True, "asr_ready": True, "tts_fallback": edge_tts is not None})
                return
            self._send_json(404, {"error": "not found"})

        def do_POST(self) -> None:
            content_length = int(self.headers.get("Content-Length", "0"))
            if content_length <= 0 or content_length > 16 * 1024 * 1024:
                self._send_json(400, {"error": "invalid content length"})
                return
            body = self.rfile.read(content_length)

            if self.path == "/asr":
                t0 = time.monotonic()
                try:
                    ct = self.headers.get("Content-Type", "")
                    audio_bytes = extract_multipart_file(ct, body) if "multipart/form-data" in ct.lower() else body
                    samples, sr = decode_audio_bytes(audio_bytes)
                    text = asr_engine.transcribe_pcm16k(samples, sr)
                    ms = int((time.monotonic() - t0) * 1000)
                    self._send_json(200, {"text": text, "ms": ms})
                except Exception as exc:
                    logger.exception("ASR failed")
                    self._send_json(500, {"error": str(exc)})
                return

            if self.path == "/tts":
                try:
                    req = json.loads(body.decode("utf-8"))
                    text = (req.get("text") or "").strip()
                    if not text:
                        self._send_json(400, {"error": "empty text"})
                        return
                    voice = req.get("voice") or "zh-CN-XiaoxiaoNeural"
                    rate = req.get("rate") or "+0%"
                    pitch = req.get("pitch") or "+0Hz"
                    mp3_bytes = asyncio.run(synthesize_edge_mp3(text, voice, rate, pitch))
                    if not mp3_bytes:
                        self._send_json(502, {"error": "empty tts audio"})
                        return
                    self.send_response(200)
                    self.send_header("Content-Type", "audio/mpeg")
                    self.send_header("Content-Length", str(len(mp3_bytes)))
                    self.end_headers()
                    self.wfile.write(mp3_bytes)
                except Exception as exc:
                    logger.exception("TTS failed")
                    self._send_json(500, {"error": str(exc)})
                return

            self._send_json(404, {"error": "not found"})

    return Handler


def main() -> None:
    host = os.environ.get("SENSEVOICE_HOST", "127.0.0.1")
    port = int(os.environ.get("SENSEVOICE_PORT", "4401"))
    model_dir = os.environ.get("SENSEVOICE_MODEL_DIR", "./model")
    num_threads = int(os.environ.get("SENSEVOICE_THREADS", "2"))

    asr_engine = ASREngine(model_dir=model_dir, num_threads=num_threads)
    server = ThreadingHTTPServer((host, port), make_handler(asr_engine))
    logger.info("SenseVoice sidecar listening on http://%s:%d", host, port)
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass
    finally:
        server.server_close()


if __name__ == "__main__":
    main()
