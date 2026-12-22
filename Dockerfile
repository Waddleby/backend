FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.27.5-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50 AS buildbase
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
  tar -xzf cli.tgz; find package -type f -name codex -exec cp {} /bin/codex \;; \
  if [ "$BUILDARCH" = "$TARGETARCH" ]; then /bin/codex --version | grep -Fx "codex-cli $CODEX_VERSION"; fi; \
  mkdir -p /home/waddleby/.codex /run/waddleby; chmod 0700 /home/waddleby/.codex /run/waddleby

RUN cp package/vendor/*/bin/codex-code-mode-host /bin/ && test -x /bin/codex-code-mode-host

FROM buildbase AS build
ENV GOTOOLCHAIN=local
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS TARGETARCH
ENV GOOS=$TARGETOS GOARCH=$TARGETARCH
RUN CGO_ENABLED=0 sh deploy/licenses.sh /licenses
ARG VERSION=dev
ARG COMMIT=""
ARG BUILD_DATE=""
RUN CGO_ENABLED=0 go build -mod=readonly -buildvcs=false -trimpath \
    -ldflags="-s -w -X waddleby.local/waddleby/contracts.Version=$VERSION -X waddleby.local/waddleby/cmd.commit=$COMMIT -X waddleby.local/waddleby/cmd.date=$BUILD_DATE" \
    -o /bin/ ./cmd/waddleby ./cmd/fixture-peer ./cmd/assistant

RUN mkdir -p $(printf "/var/lib/waddleby/settings/%s " mcp access homeassistant github google linear notion slack discord) /var/lib/waddleby/critical /var/lib/waddleby/content && chmod 0700 /var/lib/waddleby/*

FROM build AS testbuild
RUN CGO_ENABLED=0 go test -c -o /bin/database-test ./chat && \
    CGO_ENABLED=0 go test -c -o /bin/bus-test ./bus

FROM scratch AS database-test
COPY --from=build --chown=10001:10001 /var/lib/waddleby /var/lib/waddleby
COPY --from=testbuild /bin/database-test /bin/
COPY --from=testbuild /bin/bus-test /bin/
USER 10001:10001
ENTRYPOINT ["/bin/database-test", "-test.run", "^TestDatabase$", "-test.v"]

FROM scratch AS chat
COPY --from=build --chown=10001:10001 /var/lib/waddleby /var/lib/waddleby
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /bin/waddleby /bin/
COPY --from=build /licenses /usr/share/doc/waddleby
USER 10001:10001
ENTRYPOINT ["/bin/waddleby"]
CMD ["api"]

FROM scratch AS agent
COPY --from=cli /bin/codex /bin/
# Preserve package identity and license for scanners of the standalone binaries.
COPY --from=cli /go/package/package.json /usr/share/doc/codex/package.json
COPY --from=cli /bin/codex-code-mode-host /bin/
COPY --from=cli /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=cli --chown=10001:10001 /home/waddleby /home/waddleby
COPY --from=cli --chown=10001:10001 /run/waddleby /run/waddleby
COPY --from=build /bin/waddleby /bin/
COPY --from=build /licenses /usr/share/doc/waddleby
ENV HOME=/home/waddleby CODEX_HOME=/home/waddleby/.codex PATH=/bin
WORKDIR /tmp
USER 10001:10001
ENTRYPOINT ["/bin/waddleby"]
CMD ["agent"]

FROM scratch AS replay
COPY --from=build /bin/assistant /bin/fixture-peer /bin/
USER 10001:10001
ENTRYPOINT ["/bin/assistant"]
CMD ["replay"]
