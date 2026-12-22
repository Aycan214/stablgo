FROM golang:1.24-alpine AS build
RUN apk add --no-cache git && GOTOOLCHAIN=auto go install github.com/ahmed-hashim-pro/migrate-safe/cmd/migrate-safe@88abaeca540d
FROM debian:trixie-slim
COPY --from=build /go/bin/migrate-safe /usr/local/bin/
