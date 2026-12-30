# Build with the precompiled artifacts in dist/ as the context.
FROM alpine:3.23
ARG TARGETARCH
ARG REVISION
LABEL org.opencontainers.image.source="https://github.com/xlsft/safe" \
      org.opencontainers.image.revision="${REVISION}"
RUN apk add --no-cache ca-certificates openssh-client tzdata && \
    addgroup -g 65532 safe && adduser -D -u 65532 -G safe safe && \
    mkdir -p /var/lib/safe/gateway /var/cache/safe /etc/safe && \
    chown -R safe:safe /var/lib/safe /var/cache/safe
COPY safe-${TARGETARCH} /usr/local/bin/safe
USER 65532:65532
WORKDIR /etc/safe
ENTRYPOINT ["/usr/local/bin/safe"]
CMD ["serve"]

