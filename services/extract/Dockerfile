FROM golang:1.27.5-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50 AS source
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

FROM debian:trixie-slim@sha256:faa19aad47c2bab02ff384beff2e98af8a452d6a089015a639b502e123d48979
RUN apt-get update \
 && apt-get install -y --no-install-recommends poppler-utils=25.03.0-5+deb13u4 tesseract-ocr=5.5.0-1+b1 \
      tesseract-ocr-eng=1:4.1.0-2 tesseract-ocr-hin=1:4.1.0-2 \
 && rm -rf /var/lib/apt/lists/* /usr/share/doc /usr/share/man
COPY --from=build /out/extract /extract
USER 65532:65532
EXPOSE 3002
ENTRYPOINT ["/extract"]
