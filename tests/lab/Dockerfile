FROM golang:1.27-trixie AS go

FROM golang:1.27-trixie AS pebble
RUN git clone -q --depth 1 https://github.com/letsencrypt/pebble /src/pebble && cd /src/pebble && go build -o /out/pebble ./cmd/pebble

FROM debian:13-slim
RUN apt-get -qq update && DEBIAN_FRONTEND=noninteractive apt-get -qq install -y --no-install-recommends systemd systemd-sysv dbus openssh-server openssh-client git curl ca-certificates python3 procps iproute2 util-linux gcc libc6-dev openssl > /dev/null && rm -rf /var/lib/apt/lists/*
COPY --from=go /usr/local/go /usr/local/go
COPY --from=pebble /out/pebble /usr/local/bin/pebble
COPY --from=pebble /src/pebble/test /opt/pebble/test
COPY pebble.json pebble.service /opt/pebble/
RUN cp /opt/pebble/pebble.service /etc/systemd/system/pebble.service
RUN ln -s /usr/local/go/bin/go /usr/local/bin/go
ENV PATH=/usr/local/go/bin:$PATH
STOPSIGNAL SIGRTMIN+3
CMD ["/lib/systemd/systemd"]
