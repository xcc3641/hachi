# Runtime-only image. The binary is cross-compiled on the host
# (`make image` → build/linux-arm64/hachi, or build/linux-amd64/hachi with
# --platform linux/amd64); the build context is that directory.
FROM alpine:3.20

RUN apk add --no-cache ca-certificates tzdata \
 && addgroup -S -g 10001 hachi \
 && adduser -S -D -H -u 10001 -G hachi hachi \
 && mkdir -p /data \
 && chown hachi:hachi /data

COPY --chmod=0755 hachi /usr/local/bin/hachi

USER hachi:hachi
ENV HACHI_ADDR=0.0.0.0:18100 \
    HACHI_DATA_DIR=/data
VOLUME ["/data"]
EXPOSE 18100

ENTRYPOINT ["hachi"]
CMD ["serve"]
