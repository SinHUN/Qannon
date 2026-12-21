FROM node:24.24.0-bookworm-slim@sha256:57701ab7c5e907b8a28c043c4ae5dad66156fc2016bc05602f07d688cf2c0202 AS frontend
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/index.html web/tsconfig.json ./
COPY web/src/ ./src/
RUN npm run build

FROM golang:1.27.5-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e AS backend
WORKDIR /src
ENV CGO_ENABLED=0 GOTOOLCHAIN=local
COPY go.mod ./
COPY cmd/ ./cmd/
COPY internal/ ./internal/
RUN go test ./... && go build -trimpath -buildvcs=false -o /out/qannon ./cmd/qannon \
    && mkdir -p /out/state && printf '[]\n' > /out/state/rpc-nodes.json

FROM scratch
COPY --from=backend /out/qannon /qannon
COPY --from=backend /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=frontend /src/web/dist/ /web/
COPY --from=backend --chown=65532:65532 /out/state/ /var/lib/qannon/
ENV QANNON_STATE_DIR=/var/lib/qannon
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/qannon"]
CMD ["-listen", "0.0.0.0:8080", "-web-dir", "/web"]
HEALTHCHECK --interval=10s --timeout=3s --start-period=5s --retries=3 CMD ["/qannon", "healthcheck"]
