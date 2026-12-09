# objstore 배치 서비스. modernc.org/sqlite 는 순수 Go 라 cgo 없이 정적 바이너리가 된다.
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/placement ./cmd/placement

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/placement /placement
# 볼륨 디렉터리는 nonroot(65532) 가 써야 한다 — compose 의 named volume 은 이미지의 /data 소유권을 물려받는다.
COPY --from=build --chown=65532:65532 /tmp /data
USER 65532:65532
ENV PLACEMENT_DATA_DIR=/data PLACEMENT_ADDR=:8081
EXPOSE 8081
VOLUME ["/data"]
ENTRYPOINT ["/placement"]
CMD ["serve"]
