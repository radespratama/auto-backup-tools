FROM golang:1.26-alpine AS builder

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/client-backup ./cmd/client-backup

FROM alpine:3.21

# postgresql-client provides pg_dump; mariadb-client provides mysqldump/mariadb-dump.
RUN apk add --no-cache \
    ca-certificates \
    tzdata \
    postgresql17-client \
    mariadb-client

COPY --from=builder /out/client-backup /usr/local/bin/client-backup

USER 1000:1000
ENTRYPOINT ["/usr/local/bin/client-backup"]
CMD ["daemon"]
