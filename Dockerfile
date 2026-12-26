FROM golang:1.24-alpine AS builder

WORKDIR /src
ARG GOPROXY=https://goproxy.cn,direct
ENV CGO_ENABLED=0 \
    GOOS=linux \
    GOPROXY=${GOPROXY}

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN go build -trimpath -ldflags="-s -w" -o /out/syncroom ./cmd/server

FROM alpine:3.21

RUN apk add --no-cache ca-certificates ffmpeg tzdata \
    && addgroup -S syncroom \
    && adduser -S -G syncroom -h /app syncroom

WORKDIR /app
ENV TZ=Asia/Shanghai \
    MEDIA_FFPROBE=/usr/bin/ffprobe

COPY --from=builder /out/syncroom /app/syncroom

USER syncroom
EXPOSE 8083

HEALTHCHECK --interval=30s --timeout=5s --start-period=15s --retries=3 \
  CMD wget -qO- "http://${SYNCROOM_ADDR:-127.0.0.1:8083}/api/v1/health" >/dev/null || exit 1

CMD ["/app/syncroom"]
