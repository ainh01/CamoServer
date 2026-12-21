FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/server

FROM alpine:3.21
RUN adduser -D -u 10001 server && mkdir -p /artifacts && chown server:server /artifacts
USER server
WORKDIR /app
COPY --from=build /out/server /app/server
EXPOSE 3323
ENTRYPOINT ["/app/server"]
