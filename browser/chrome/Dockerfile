# The image browser: Chromium with a virtual screen and the relay that guards its
# control connection.
# Build from the repository root: docker build -f browser/chrome/Dockerfile .
FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.27.5-trixie@sha256:0927a69e8e51ee2a7c8a9eebd81faf0dc9b363f3192a7e84f8c9b41635565f3c AS relay
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY browser/*.go browser/
COPY cmd/chrome-relay/*.go cmd/chrome-relay/
COPY LICENSE NOTICE ./
COPY deploy/licenses.sh deploy/
ARG TARGETOS TARGETARCH
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -mod=readonly -trimpath -ldflags="-s -w" -o /out/chrome-relay ./cmd/chrome-relay && \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH sh deploy/licenses.sh /out/doc ./cmd/chrome-relay

FROM docker.io/library/debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979 AS browser
# chromium is free software, so a public image may contain it. Google's terms
# forbid passing on chrome. Whoever builds the image for themselves can choose it.
ARG BROWSER=chromium
RUN set -eu; \
  apt-get update; \
  apt-get upgrade -y; \
  apt-get install -y --no-install-recommends ca-certificates curl tini xvfb fonts-liberation fonts-noto-core fonts-noto-cjk fonts-noto-color-emoji; \
  case "$BROWSER" in \
    chrome) \
      apt-get install -y --no-install-recommends gnupg; \
      curl -fsSL https://dl.google.com/linux/linux_signing_key.pub -o /tmp/google.pub; \
      export GNUPGHOME="$(mktemp -d)"; \
      gpg --batch --quiet --import /tmp/google.pub; \
      gpg --batch --export EB4C1BFD4F042F6DDDCCEC917721F63BD38B4796 > /usr/share/keyrings/google.gpg; \
      gpg --batch --show-keys --with-colons /usr/share/keyrings/google.gpg | grep -q '^fpr:::::::::EB4C1BFD4F042F6DDDCCEC917721F63BD38B4796:'; \
      echo "deb [signed-by=/usr/share/keyrings/google.gpg] https://dl.google.com/linux/chrome/deb/ stable main" > /etc/apt/sources.list.d/google-chrome.list; \
      apt-get update; apt-get install -y --no-install-recommends google-chrome-stable; \
      apt-get purge -y --auto-remove gnupg; rm -rf "$GNUPGHOME" /tmp/google.pub;; \
    chromium) \
      apt-get install -y --no-install-recommends chromium; \
      ln -s /usr/bin/chromium /usr/bin/google-chrome-stable;; \
    *) echo "BROWSER must be chrome or chromium" >&2; exit 1;; \
  esac; \
  rm -rf /var/lib/apt/lists/* /etc/cron.daily/google-chrome; \
  mkdir -p /profile /etc/opt/chrome/policies/managed /etc/chromium/policies/managed; \
  mkdir -p /usr/share/doc/waddleby; \
  dpkg-query -W -f '${Package} ${Version} ${Architecture} from ${source:Package} ${source:Version}\n' > /usr/share/doc/waddleby/debian-packages.txt; \
  useradd --uid 10001 --home-dir /profile --no-create-home chrome; chown 10001:10001 /profile
COPY browser/chrome/policy.json /etc/opt/chrome/policies/managed/waddleby.json
COPY browser/chrome/policy.json /etc/chromium/policies/managed/waddleby.json
COPY --from=relay /out/chrome-relay /usr/local/bin/
COPY --from=relay /out/doc /usr/share/doc/waddleby
ENV HOME=/profile
USER 10001:10001
ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/chrome-relay"]
