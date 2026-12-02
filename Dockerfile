# shortcut: build-docker passes no build args, so the in-image binary reports
# version "dev"; wire VERSION through when it matters in-cluster.
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -ldflags "-s -w -X drifthound/internal/cli.version=${VERSION}" -o /drifthound ./cmd/drifthound

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /drifthound /drifthound
EXPOSE 8080
ENTRYPOINT ["/drifthound"]
CMD ["serve"]
