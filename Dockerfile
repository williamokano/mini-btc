# Single image with every binary from ./cmd (node, miner, wallet, ...).
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/...

FROM alpine:3
RUN adduser -D -h /data minibtc && mkdir -p /data/wallets /data/chain && chown -R minibtc /data
COPY --from=build /out/ /usr/local/bin/
USER minibtc
WORKDIR /data
ENV MINIBTC_WALLETS=/data/wallets
# 8333 = P2P between nodes; 8080 = HTTP API + visual explorer
EXPOSE 8333 8080
HEALTHCHECK --interval=10s --timeout=3s CMD wget -qO- http://127.0.0.1:8080/api/status >/dev/null || exit 1
ENTRYPOINT ["node"]
CMD ["-listen", ":8333", "-http", ":8080", "-dnsseed", "seed", "-datadir", "/data/chain"]
