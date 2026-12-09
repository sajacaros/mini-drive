# objstore 데이터 노드. modernc.org/sqlite 는 순수 Go 라 cgo 없이 정적 바이너리가 된다.
FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/datanode ./cmd/datanode

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/datanode /datanode
# 볼륨 디렉터리는 nonroot(65532) 가 써야 한다 — compose 의 named volume 은 이미지의 /data 소유권을 물려받는다.
COPY --from=build --chown=65532:65532 /tmp /data
USER 65532:65532
ENV DATANODE_DATA_DIR=/data DATANODE_ADDR=:8080
EXPOSE 8080
VOLUME ["/data"]
ENTRYPOINT ["/datanode"]
CMD ["serve"]
