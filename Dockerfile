FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod *.go picks.html ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /hn-harvest .

FROM alpine:3.22
COPY --from=build /hn-harvest /usr/local/bin/hn-harvest
COPY deploy/crontab /etc/crontabs/root
CMD ["crond", "-f", "-l", "6"]
