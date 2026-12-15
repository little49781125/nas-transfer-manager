FROM golang:1.26.10-alpine@sha256:87c65a688975c0b1d4585d204874c45ca78354670e3a5f11368c5a492303d696 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ntm ./cmd/ntm
COPY cmd/ntm-image ./cmd/ntm-image
COPY internal ./internal
COPY LICENSE NOTICE THIRD_PARTY_NOTICES.md ./
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -buildvcs=false -ldflags="-s -w" -o /ntm ./cmd/ntm
RUN CGO_ENABLED=0 go run ./cmd/ntm-image -collect-licenses /notices -binary /ntm
RUN mkdir -p /rootfs/data && chmod 0700 /rootfs/data && chown 61042:61042 /rootfs/data

FROM scratch
COPY --from=build /ntm /ntm
COPY --from=build /notices /licenses
COPY --from=build /src/LICENSE /licenses/PROJECT-LICENSE
COPY --from=build /src/NOTICE /licenses/PROJECT-NOTICE
# Copy the directory as a child of a staging tree. Copying the contents of an
# empty /data directly to a new destination creates that destination as0755.
COPY --from=build /rootfs/ /
ENV GOMAXPROCS=1 GOMEMLIMIT=96MiB TMPDIR=/tmp
USER 61042:61042
EXPOSE 8443
ENTRYPOINT ["/ntm"]
