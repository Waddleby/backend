FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.27.5-trixie@sha256:0927a69e8e51ee2a7c8a9eebd81faf0dc9b363f3192a7e84f8c9b41635565f3c AS buildbase
FROM buildbase AS cli
ARG CODEX_VERSION=0.177.1
ARG TARGETARCH
ARG BUILDARCH
RUN set -eu; case "$TARGETARCH" in \
  arm64) arch=arm64; sum='R9GrySDMC4AgfeBUp+bMJMOfxUVwXbIQukNxUbMmnM2g5A/+PxcirrrprxXmSSeWXPWET3m4DHSddtVyJMlnyw==' ;; \
  amd64) arch=x64; sum='Mc+UOWLJuphmX1b19+VbfEF1nGslYIhrI5Rpn69LRFDmadZiC3GyfcV76y7VbT/7mh8/Kvkz9RRvtkceho5VGQ==' ;; \
  *) exit 1 ;; esac; \
  curl -fsSL --retry 3 "https://registry.npmjs.org/@openai/codex/-/codex-$CODEX_VERSION-linux-$arch.tgz" -o cli.tgz; \
  test "$(openssl dgst -sha512 -binary cli.tgz | base64 -w0)" = "$sum"; \
  tar -xzf cli.tgz; mkdir -p /codex/bin /codex/usr/share/doc/codex; \
  cp package/vendor/*/bin/codex package/vendor/*/bin/codex-code-mode-host /codex/bin/; \
  cp package/package.json /codex/usr/share/doc/codex/; \
  test -x /codex/bin/codex-code-mode-host; \
  if [ "$BUILDARCH" = "$TARGETARCH" ]; then /codex/bin/codex --version | grep -Fx "codex-cli $CODEX_VERSION"; fi; \
  find /codex -exec touch -h -t 197001010000.00 {} +

# Directories and certificates that rarely change, with fixed timestamps.
FROM buildbase AS files
RUN set -eu; umask 077; \
  mkdir -p /certs/etc/ssl/certs /agent/home/waddleby/.codex /agent/run/waddleby /data/var/lib/waddleby/critical /data/var/lib/waddleby/content; \
  for name in mcp access homeassistant github google linear notion slack discord t3code; do mkdir -p "/data/var/lib/waddleby/settings/$name"; done; \
  cp /etc/ssl/certs/ca-certificates.crt /certs/etc/ssl/certs/; \
  chmod -R a+rX /certs; chmod 0755 /agent/home /agent/home/waddleby /agent/run /agent/run/waddleby /data/var /data/var/lib /data/var/lib/waddleby /data/var/lib/waddleby/settings/*; \
  chown -R 10001:10001 /agent/home/waddleby /agent/run/waddleby /data/var/lib/waddleby; \
  find /certs /agent /data -exec touch -h -t 197001010000.00 {} +

FROM buildbase AS build
ENV GOTOOLCHAIN=local
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG TARGETOS TARGETARCH
ENV GOOS=$TARGETOS GOARCH=$TARGETARCH
ARG VERSION=dev
ARG COMMIT=""
ARG BUILD_DATE=""
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    sh deploy/build.sh /out

FROM build AS testbuild
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go test -c -o /bin/database-test ./chat && \
    CGO_ENABLED=0 go test -c -o /bin/bus-test ./bus

# The main image workflow replaces this stage with files it built using a warm
# compiler cache. Releases and local builds compile everything here.
FROM scratch AS binaries
ARG TARGETOS TARGETARCH
COPY --from=build /out/ /$TARGETOS/$TARGETARCH/

FROM scratch AS database-test
COPY --link --from=files /data/ /
COPY --from=testbuild /bin/database-test /bin/
COPY --from=testbuild /bin/bus-test /bin/
USER 10001:10001
ENTRYPOINT ["/bin/database-test", "-test.run", "^TestDatabase$", "-test.v"]

FROM scratch AS chat
ARG TARGETOS TARGETARCH
COPY --link --from=files /certs/ /
COPY --link --from=files /data/ /
COPY --link --from=binaries /$TARGETOS/$TARGETARCH/bin/waddleby /bin/
COPY --link --from=binaries /$TARGETOS/$TARGETARCH/usr/ /usr/
USER 10001:10001
ENTRYPOINT ["/bin/waddleby"]
CMD ["api"]

FROM scratch AS agent
ARG TARGETOS TARGETARCH
# The package manifest and license identify the CLI to scanners.
COPY --link --from=cli /codex/ /
COPY --link --from=files /certs/ /
COPY --link --from=files /agent/ /
COPY --link --from=binaries /$TARGETOS/$TARGETARCH/bin/waddleby /bin/
COPY --link --from=binaries /$TARGETOS/$TARGETARCH/usr/ /usr/
ENV HOME=/home/waddleby CODEX_HOME=/home/waddleby/.codex PATH=/bin
WORKDIR /tmp
USER 10001:10001
ENTRYPOINT ["/bin/waddleby"]
CMD ["agent"]

FROM scratch AS replay
COPY --from=build /out/bin/assistant /out/bin/fixture-peer /bin/
USER 10001:10001
ENTRYPOINT ["/bin/assistant"]
CMD ["replay"]
