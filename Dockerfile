# syntax=docker/dockerfile:1.7-labs
FROM golang:1.25-trixie

WORKDIR /app

# Copy the database in its own layer to improve caching when pushing to ECR
COPY dataset/compounds.db ./dataset/compounds.db
COPY --exclude=dataset/compounds.db . .

# Build the server binary. VERSION carries the release tag (git describe) in
# CI and is injected into the binary so /healthz and MCP service_info report it
ARG VERSION=dev
RUN go mod download
RUN go build -ldflags "-X main.version=${VERSION}" -o ctslite ./server

EXPOSE 8080
CMD ["./ctslite"]

