# syntax=docker/dockerfile:1
FROM golang:1.27.1-alpine AS builder
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/ev-pnc-simulator ./cmd/ev-pnc-simulator

FROM gcr.io/distroless/static-debian12:nonroot
WORKDIR /app
COPY --from=builder /out/ev-pnc-simulator /ev-pnc-simulator
USER nonroot:nonroot
EXPOSE 8080
ENTRYPOINT ["/ev-pnc-simulator"]
CMD ["--host", "0.0.0.0", "--port", "8080"]
