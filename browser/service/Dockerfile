# Operates Chrome for the owner and the browsing agent.
# Build from the repository root: docker build -f browser/service/Dockerfile .
FROM docker.io/library/node:26-trixie-slim AS dependencies
WORKDIR /app
RUN npm install --global pnpm@12.29.0
COPY browser/service/package.json browser/service/pnpm-lock.yaml ./
RUN pnpm install --prod --frozen-lockfile --ignore-scripts

FROM docker.io/library/node:26-trixie-slim
WORKDIR /app
COPY --from=dependencies /app/node_modules node_modules
COPY browser/service/package.json ./
COPY browser/service/src src
USER 10001:10001
CMD ["node", "src/server.ts"]
