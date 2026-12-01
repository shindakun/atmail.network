ARG SPACES_IMAGE=atmail-spaces-build:355b73380411

# The Go read client's e2e tool (docs/0003-m1-plan.md §6.4).
FROM docker.io/library/golang:1.27-alpine AS go-tools
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY atmail atmail
COPY cmd cmd
COPY internal internal
COPY lexicons lexicons
COPY migrations migrations
RUN CGO_ENABLED=0 go build -trimpath -o /out/atmail-e2eread ./atmail/internal/tools/e2eread
RUN CGO_ENABLED=0 go build -trimpath -o /out/atmail-e2email ./atmail/internal/tools/e2email
RUN CGO_ENABLED=0 go build -trimpath -o /out/atmail-e2eoauth ./atmail/internal/tools/e2eoauth
RUN CGO_ENABLED=0 go build -trimpath -o /out/atmaild ./cmd/atmaild

FROM ${SPACES_IMAGE}
COPY --from=go-tools /out/atmail-e2eread /usr/local/bin/atmail-e2eread
COPY --from=go-tools /out/atmail-e2email /usr/local/bin/atmail-e2email
COPY --from=go-tools /out/atmaild /usr/local/bin/atmaild
COPY --from=go-tools /out/atmail-e2eoauth /usr/local/bin/atmail-e2eoauth
WORKDIR /harness
COPY sdks/ts/package*.json sdks/ts/
RUN npm ci --prefix sdks/ts --ignore-scripts --legacy-peer-deps
COPY lexicons lexicons
COPY conformance conformance
COPY sdks/ts sdks/ts
RUN node sdks/ts/scripts/link-spaces.mjs /app
RUN npm run build --prefix sdks/ts
COPY e2e e2e
COPY examples/webapp examples/webapp
RUN node e2e/scripts/link-deps.mjs /app
RUN npm run lint --prefix sdks/ts && npm run format:check --prefix sdks/ts
RUN npm run check --prefix e2e
RUN npm run check --prefix examples/webapp && npm run build --prefix examples/webapp
WORKDIR /harness/e2e
CMD ["npm", "test"]
