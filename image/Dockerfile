# The browser container: Chromium on a virtual screen, noVNC for the live view and
# Playwright MCP for the agent. Build from the repository root:
#   docker build -f image/Dockerfile -t orbit-browser .
FROM golang:1.27-bookworm AS build
WORKDIR /src
# The "ca" secret is only for build machines behind an intercepting proxy.
COPY go.mod go.sum ./
RUN --mount=type=secret,id=ca if [ -f /run/secrets/ca ]; then cp /run/secrets/ca /usr/local/share/ca-certificates/build.crt && update-ca-certificates; fi && go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /orbit-browser ./cmd/orbit-browser

FROM node:22-bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends \
      chromium chromium-sandbox xvfb x11vnc openbox novnc websockify curl ca-certificates tzdata \
      fonts-liberation fonts-noto-core fonts-noto-cjk fonts-noto-color-emoji \
 && rm -rf /var/lib/apt/lists/*
RUN --mount=type=secret,id=ca if [ -f /run/secrets/ca ]; then export NODE_EXTRA_CA_CERTS=/run/secrets/ca; fi; \
    npm install -g @playwright/mcp@0.0.88 && npm cache clean --force
RUN useradd --create-home --uid 10001 browser && mkdir -p /tmp/.X11-unix && chmod 1777 /tmp/.X11-unix
COPY --from=build /orbit-browser /usr/local/bin/orbit-browser
COPY --chmod=755 image/entrypoint.sh /usr/local/bin/entrypoint.sh
ENV DISPLAY=:0
EXPOSE 6080
ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]
