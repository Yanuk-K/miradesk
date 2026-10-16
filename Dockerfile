FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/miradesk ./cmd/miradesk

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/miradesk /miradesk
ENV MMR_ADDR=:7070 MMR_DATA_DIR=/data
VOLUME ["/data"]
EXPOSE 7070
ENTRYPOINT ["/miradesk", "serve"]
