ARG SPACES_IMAGE=atmail-spaces-build:355b73380411
FROM ${SPACES_IMAGE}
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
