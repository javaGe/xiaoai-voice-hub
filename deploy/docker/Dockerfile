FROM golang:1.24-alpine AS builder

WORKDIR /src
RUN apk add --no-cache git ca-certificates tzdata

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/voice-hub ./cmd/voice-hub

FROM alpine:3.21

RUN apk add --no-cache ca-certificates tzdata
WORKDIR /app

COPY --from=builder /out/voice-hub /app/voice-hub
COPY configs/config.example.yaml /app/config.example.yaml

EXPOSE 4399
ENTRYPOINT ["/app/voice-hub"]
CMD ["-config", "/app/config.yaml"]
