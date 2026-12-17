FROM node:24-alpine

WORKDIR /app
COPY package.json NOTICE LICENSE-MIT LICENSE-APACHE ./
COPY src ./src

RUN mkdir -p /data && chown -R node:node /data /app
USER node

ENV LISTEN_ADDR=:8082 \
    DATA_DIR=/data \
    NODE_OPTIONS=--max-old-space-size=768
EXPOSE 8082
VOLUME ["/data"]
CMD ["node", "src/server.mjs"]
