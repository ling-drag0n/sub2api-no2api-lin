# Sub2API Docker Image

Sub2API is an AI API Gateway Platform for distributing and managing AI product subscription API quotas.

## Quick Start

```bash
docker run --rm ghcr.io/ling-drag0n/sub2api-no2api-lin:latest --version
```

## Docker Compose

For a **new installation**, run these commands in an empty deployment directory.
The preparation script downloads this fork's Compose template as `docker-compose.yml`
and generates `.env` with fresh credentials. Keep this file for future updates.

```bash
curl -fsSL https://raw.githubusercontent.com/ling-drag0n/sub2api-no2api-lin/main/deploy/docker-deploy.sh -o docker-deploy.sh
# Review the script before running it.
bash ./docker-deploy.sh
docker compose config --images
docker compose up -d
docker compose logs -f sub2api
```

For **updates**, use the same directory and existing `.env`. Do not rerun the
preparation script. With the database and Redis running, update just the app:

```bash
docker compose pull sub2api
docker compose up -d --no-deps sub2api
```

See [Redis Tuning](./REDIS_TUNING.md) for memory sizing and the `50k+ RPM` preset.

## Startup and Database Recovery

Sub2API applies migrations during startup. PostgreSQL may still be recovering
briefly after a host or Docker daemon restart, so the application retries only
transient PostgreSQL startup and connection-class errors with bounded
exponential backoff. Invalid credentials, migration checksum mismatches, SQL
errors, and other permanent failures still stop startup immediately.

The full Compose health check verifies both `pg_isready` and a simple SQL query.
`depends_on: condition: service_healthy` orders a fresh Compose start, while the
application-level retry also covers restored containers after a daemon restart.

## Supported Architectures

- `linux/amd64`
- `linux/arm64`

## Tags

- `latest` and `main` - Latest published build of the `main` branch
- `sha-<short-commit>` - Build for a specific commit

For a reproducible deployment, set `SUB2API_IMAGE` in `.env` to the full
image name with its `@sha256:` digest from GHCR.

## Links

- [GitHub Repository](https://github.com/ling-drag0n/sub2api-no2api-lin)
- [Deployment Guide](https://github.com/ling-drag0n/sub2api-no2api-lin/blob/main/deploy/README.md)
- [Upstream Project](https://github.com/DR-lin-eng/sub2api-no2api)
