FROM golang:1.25-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/sql-agent ./cmd/server

FROM node:24-bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/* \
    && mkdir -p /opt/mysql-mcp /app/config /app/data \
    && npm install --prefix /opt/mysql-mcp mcp-server-mysql@1.0.42 --omit=dev \
    && chown -R node:node /app
WORKDIR /app
COPY .sql-agent-root /app/.sql-agent-root
COPY --from=build /out/sql-agent /usr/local/bin/sql-agent
COPY config/sql_agent.example.json /app/config/sql_agent.example.json
ENV SQL_AGENT_ADDR=0.0.0.0:8081 MCP_ENTRY=/opt/mysql-mcp/node_modules/mcp-server-mysql/index.js
USER node
EXPOSE 8081
ENTRYPOINT ["sql-agent"]
