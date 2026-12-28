FROM golang:1.26-alpine AS build
WORKDIR /src
COPY recorder/ .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /recorder .
FROM alpine:3.23
RUN apk add --no-cache ca-certificates && adduser -D -u 10001 recorder
USER recorder
COPY --from=build /recorder /usr/local/bin/zashboard-recorder
ENTRYPOINT ["zashboard-recorder"]
CMD ["serve","--config","/data/config.json"]
