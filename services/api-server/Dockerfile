FROM golang:1.26-bookworm AS builder
WORKDIR /src
COPY go.* ./
RUN go mod download
COPY *.go ./
RUN CGO_ENABLED=0 go build -o /api .
FROM scratch
COPY --from=builder /api /api
USER 10001:10001
ENTRYPOINT ["/api"]
