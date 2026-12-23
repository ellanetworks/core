FROM ubuntu:26.04 AS softhsm
RUN apt-get update \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends softhsm2 opensc \
 && rm -rf /var/lib/apt/lists/*
COPY softhsm-tokens.sh /softhsm-tokens.sh
RUN sh /softhsm-tokens.sh /out

FROM ella-core:latest
COPY --from=busybox:stable-glibc /bin/busybox /bin/busybox
COPY --from=softhsm /out/ /
