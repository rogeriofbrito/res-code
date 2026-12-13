FROM golang:1.26-alpine AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/res-code ./cmd/res-code

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/res-code /res-code
USER nonroot:nonroot
ENTRYPOINT ["/res-code"]
