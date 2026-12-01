FROM golang:1.23.0 AS builder
ENV GOPROXY=https://proxy.golang.org,https://goproxy.io,https://goproxy.cn,direct
WORKDIR /app
COPY go.mod go.sum ./
RUN for i in 1 2 3 4 5; do go mod download && break; echo retry $i; sleep 10; done
COPY . .
RUN ./build.sh

FROM ubuntu:latest
RUN apt update -y && apt install -y ffmpeg psmisc && apt-get clean
WORKDIR /app
COPY --from=builder /app/teamgramd/ /app/
RUN chmod +x /app/docker/entrypoint.sh
ENTRYPOINT /app/docker/entrypoint.sh
