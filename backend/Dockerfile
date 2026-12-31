# --- build ---
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/fleetpulse ./cmd/server

# --- run: a ~10 MB image with no shell ---
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/fleetpulse /fleetpulse
ENV PORT=8080
EXPOSE 8080
ENTRYPOINT ["/fleetpulse"]
