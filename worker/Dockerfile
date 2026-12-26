FROM node:24-alpine@sha256:deb5d6677935319519001805859a80efb24b45a7e9e291f574809f3b938eba6f

WORKDIR /app
COPY package.json NOTICE LICENSE LICENSE-MIT LICENSE-APACHE ./
COPY src ./src

RUN mkdir -p /data && chown -R node:node /data /app
USER node

ENV LISTEN_ADDR=:8082 \
    DATA_DIR=/data \
    NODE_OPTIONS=--max-old-space-size=768
EXPOSE 8082
VOLUME ["/data"]
STOPSIGNAL SIGTERM
CMD ["node", "src/server.mjs"]
