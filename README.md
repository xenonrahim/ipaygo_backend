# Rahim Vai Gateway — Backend

Role-based payment-gateway API built with **Go (Gin)** and **PostgreSQL**.

## Stack
- Go + Gin HTTP framework
- PostgreSQL (pgx driver)
- JWT authentication with bcrypt password hashing
- Role-based access control (admin, merchant, partner, agent)

## Running with Docker

```bash
docker compose up -d --build
```

The API is served on `http://localhost:8081`.

## Environment

Copy `.env.example` to `.env` and adjust as needed:

```bash
cp .env.example .env
```

| Variable | Description |
| --- | --- |
| `BACKEND_PORT` | Host port for the API (default `8081`) |
| `DB_*` | PostgreSQL connection settings |
| `JWT_SECRET` | Secret used to sign JWTs |
| `CORS_ALLOWED_ORIGINS` | Comma-separated allowed origins |

## Key endpoints

| Method | Path | Description |
| --- | --- | --- |
| `POST` | `/api/auth/login` | Sign in, returns JWT + permissions |
| `GET` | `/api/auth/me` | Current session |
| `GET` | `/api/users` | List users (scoped by role) |
| `POST` | `/api/users` | Create a user / agent |
| `PATCH` | `/api/users/:id/status` | Enable / disable a user |
| `POST` | `/api/users/:id/impersonate` | Admin "login as" another user |
| `GET` | `/api/partners/:id/agents` | Agents under a partner |
| `GET` | `/api/roles` | Roles with their permissions |
| `PUT` | `/api/roles/:role/permissions` | Update a role's permissions |

## Health

`GET /health` reports API and database connectivity.
