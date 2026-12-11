FROM golang:1.27.4-trixie@sha256:0265811751813d84b20ece57dc7af6c2f9832595c5e8dc3d138f05aca9f9bf28 AS source
WORKDIR /src
COPY contracts/ contracts/
COPY kit/ kit/
COPY services/extract/go.mod services/extract/go.sum services/extract/
WORKDIR /src/services/extract
RUN go mod download
COPY services/extract/ .

FROM source AS test
RUN apt-get update \
 && apt-get install -y --no-install-recommends poppler-utils=25.03.0-5+deb13u4 tesseract-ocr=5.5.0-1+b1 \
      tesseract-ocr-eng=1:4.1.0-2 tesseract-ocr-hin=1:4.1.0-2 \
 && rm -rf /var/lib/apt/lists/*
RUN go test -race ./...

FROM source AS build
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/extract ./cmd/extract

FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0
RUN apt-get update \
 && apt-get install -y --no-install-recommends poppler-utils=25.03.0-5+deb13u4 tesseract-ocr=5.5.0-1+b1 \
      tesseract-ocr-eng=1:4.1.0-2 tesseract-ocr-hin=1:4.1.0-2 \
 && rm -rf /var/lib/apt/lists/* /usr/share/doc /usr/share/man
COPY --from=build /out/extract /extract
USER 65532:65532
EXPOSE 3002
ENTRYPOINT ["/extract"]
