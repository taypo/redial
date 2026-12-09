# Builds redial from this checkout, for trying it in a container. No image is
# published; build it yourself:
#
#   docker build -t redial .
#   docker run -it --rm -v ~/.config/redial:/root/.config/redial -v ~/.ssh:/root/.ssh:ro redial

FROM golang:1.27.4-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /redial ./cmd/redial

FROM alpine:3.25
RUN apk add --no-cache openssh-client git mc
COPY --from=build /redial /usr/local/bin/redial
ENTRYPOINT ["redial"]
