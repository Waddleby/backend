FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.27.5-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50 AS buildbase
# Directories and certificates that rarely change, with fixed timestamps.
FROM buildbase AS files
RUN set -eu; umask 077; \
  mkdir -p /certs/etc/ssl/certs /agent/home/waddleby /agent/run/waddleby /agent/var/lib/waddleby/plan /agent/opt/waddleby/skills /data/var/lib/waddleby/critical /data/var/lib/waddleby/content; \
  for name in mcp access homeassistant github google linear notion slack discord t3code; do mkdir -p "/data/var/lib/waddleby/settings/$name"; done; \
  cp /etc/ssl/certs/ca-certificates.crt /certs/etc/ssl/certs/; \
  chmod -R a+rX /certs /agent/opt; chmod 0755 /agent/home /agent/home/waddleby /agent/run /agent/run/waddleby /agent/var /agent/var/lib /agent/var/lib/waddleby /data/var /data/var/lib /data/var/lib/waddleby /data/var/lib/waddleby/settings/*; \
  chown -R 10001:10001 /agent/home/waddleby /agent/run/waddleby /agent/var/lib/waddleby /data/var/lib/waddleby; \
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
    CGO_ENABLED=0 go test -c -trimpath -o /bin/database-test ./chat && \
    CGO_ENABLED=0 go test -c -trimpath -o /bin/bus-test ./bus

# The main image workflow and the database test replace these two stages with
# files they built using a warm compiler cache. Releases and local builds
# compile everything here.
FROM scratch AS testbinaries
COPY --from=testbuild /bin/database-test /bin/bus-test /
FROM scratch AS binaries
ARG TARGETOS TARGETARCH
COPY --from=build /out/ /$TARGETOS/$TARGETARCH/

FROM scratch AS database-test
COPY --link --from=files /data/ /
COPY --from=testbinaries /database-test /bus-test /bin/
USER 10001:10001
ENTRYPOINT ["/bin/database-test"]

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
COPY --link --from=files /certs/ /
COPY --link --from=files /agent/ /
COPY --link --from=binaries /$TARGETOS/$TARGETARCH/bin/waddleby /bin/
COPY --link --from=binaries /$TARGETOS/$TARGETARCH/usr/ /usr/
ENV HOME=/home/waddleby PATH=/bin \
  WADDLEBY_PLAN_DIR=/var/lib/waddleby/plan WADDLEBY_SKILLS_DIR=/opt/waddleby/skills
WORKDIR /tmp
USER 10001:10001
ENTRYPOINT ["/bin/waddleby"]
CMD ["agent"]

FROM scratch AS replay
ARG TARGETOS TARGETARCH
COPY --from=binaries /$TARGETOS/$TARGETARCH/bin/assistant /bin/
USER 10001:10001
ENTRYPOINT ["/bin/assistant"]
CMD ["replay"]
