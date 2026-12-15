FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN addgroup -S giteye && adduser -S -G giteye giteye && \
    mkdir -p /out/etc && touch /out/etc/localtime
RUN go mod download
COPY cmd/ cmd/
COPY internal/ internal/
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -mod=readonly -trimpath -ldflags="-s -w" -o /out/giteye ./cmd/giteye

FROM scratch
WORKDIR /app
COPY --from=build /etc/passwd /etc/group /etc/
COPY --from=build /out/etc/localtime /etc/
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/giteye /usr/local/bin/giteye
USER giteye
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/giteye"]
