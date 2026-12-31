FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY main.go ./
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -o /audio2note .

FROM node:24-slim
RUN apt-get update \
  && apt-get install -y --no-install-recommends ca-certificates ffmpeg \
  && rm -rf /var/lib/apt/lists/* \
  && npm install -g @anthropic-ai/claude-code \
  && mkdir -p /data /work /skills && chown node:node /data /work
COPY --from=build /audio2note /usr/local/bin/audio2note
USER node
# claude may read its working directory freely, so give it an empty one.
WORKDIR /work
ENV DISABLE_AUTOUPDATER=1
EXPOSE 8484
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s \
  CMD node -e "fetch('http://127.0.0.1:8484/healthz').then(r => process.exit(r.ok ? 0 : 1), () => process.exit(1))"
CMD ["audio2note", "serve", "--data-dir", "/data", "--skills-dir", "/skills", "--claude-skills-dir", "/home/node/.claude/skills"]
