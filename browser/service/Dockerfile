# The image browser-control: operates the browser for the owner and the browsing agent.
# Build from the repository root: docker build -f browser/service/Dockerfile .
# None of the packages has native code.
FROM --platform=$BUILDPLATFORM docker.io/library/node:26-trixie-slim@sha256:a74d637856659a6f5bb7e8e815a0c9c0be1901711ae0d0279c1e8a53e8d0c27e AS dependencies
WORKDIR /app
RUN npm install --global pnpm@12.29.0
COPY browser/service/package.json browser/service/pnpm-lock.yaml ./
RUN pnpm install --prod --frozen-lockfile --ignore-scripts

FROM docker.io/library/node:26-trixie-slim@sha256:a74d637856659a6f5bb7e8e815a0c9c0be1901711ae0d0279c1e8a53e8d0c27e AS browser-control
WORKDIR /app
COPY --from=dependencies /app/node_modules node_modules
COPY browser/service/package.json ./
COPY browser/service/src src
COPY LICENSE NOTICE /usr/share/doc/waddleby/
USER 10001:10001
CMD ["node", "src/server.ts"]
