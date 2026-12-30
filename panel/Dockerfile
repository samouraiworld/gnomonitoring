FROM node:22.23.4-alpine3.24@sha256:fe4f6d74e20370acb04ad889077d14d0f64a9c8ea6a42bc60cddf1e844699914 AS build
WORKDIR /app
COPY package*.json ./
RUN npm ci --include=dev --include=optional --include=peer
COPY . .
RUN npm run build

FROM nginx:1.31.11-alpine3.24@sha256:25a0ee122bb000ec1286aa01f6dd34c8e01fb1a2c730e723398c513093cdc2c8 AS serve
RUN apk add --no-cache --upgrade 'brotli-libs>=1.2.1-r0' 'busybox>=1.37.0-r32' 'busybox-binsh>=1.37.0-r32' 'curl>=8.23.0-r0' 'libcrypto3>=3.5.10-r0' 'libcurl>=8.23.0-r0' 'libexpat>=2.11.0-r0' 'libssl3>=3.5.10-r0' 'libxml2>=2.13.9-r5' 'libxslt>=1.1.43-r4' 'ssl_client>=1.37.0-r32'
COPY --from=build /app/dist /usr/share/nginx/html
COPY nginx.conf /etc/nginx/conf.d/default.conf
EXPOSE 80
CMD ["nginx", "-g", "daemon off;"]
