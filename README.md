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

## Balance & the transaction ledger

`balance_transactions` holds one row per money movement on one account. Rows are
never edited after they settle and never deleted — a mistake is undone with a
compensating reversal row, so the ledger always adds up to the balance.

### Lifecycle

```
draft ──submit──► pending ──approve──► completed ──reverse──► reversed
  │                  │  └───reject───► failed
  └──delete          └───cancel───► cancelled
```

| Status | What it means | Money moved |
| --- | --- | --- |
| `draft` | Parked, not yet in the review queue. Editable and deletable. | none |
| `pending` | Waiting on a reviewer. | a withdrawal's hold is already taken |
| `completed` | Settled. | yes |
| `failed` | Rejected by a reviewer; the reason is in `review_note`. | released |
| `cancelled` | Withdrawn by the requester before review. | released |
| `reversed` | Undone by a later reversal row. | yes, then given back |

### Money semantics

- `users.balance` — spendable balance. A pending withdrawal has **already** left it.
- `users.held` — what pending withdrawals have locked (amount + charge), for reporting.
- `users.credit_limit` — how far below zero the balance may go.

A deposit credits `amount − charge` on approval. A withdrawal takes
`amount + charge` out of the balance the moment it is submitted, so the same
money cannot be requested twice; approving only clears the hold, and rejecting
or cancelling gives it back. Drafts are priced when they are submitted, not when
they are saved, so one that sits for a week settles at the rates in force on the
day it goes in for review.

`note` is the requester's; `review_note` is the reviewer's. Neither overwrites
the other.

### Who can do what

| Action | admin | partner | merchant / agent |
| --- | --- | --- | --- |
| Request a deposit / withdrawal on own account | ✓ | ✓ | ✓ |
| Request one on an assigned agent's account | ✓ | ✓ | — |
| Save, edit, submit or delete own draft | ✓ | ✓ | ✓ |
| Cancel own pending request | ✓ | ✓ | ✓ |
| Approve / reject / reverse | ✓ | — | — |
| Instant adjustment, credit limit | ✓ | — | — |
| Move own balance to or from an assigned agent | ✓ | ✓ | — |

Reads are scoped the same way: a merchant or agent sees only its own rows, a
partner sees its own plus its agents', and a draft is visible only to whoever
created it.

### Transaction endpoints

| Method | Path | Description |
| --- | --- | --- |
| `POST` | `/api/users/:id/deposit` | Request a deposit. `"draft": true` parks it. |
| `POST` | `/api/users/:id/withdraw` | Request a withdrawal. `"draft": true` parks it. |
| `POST` | `/api/users/:id/transfer` | Partner funds (`add`) or claws back from (`withdraw`) its agent |
| `POST` | `/api/users/:id/balance` | Admin instant adjustment |
| `PUT` | `/api/users/:id/credit-limit` | Set a credit limit |
| `PATCH` | `/api/transactions/:id` | Edit a draft |
| `POST` | `/api/transactions/:id/submit` | Send a draft in for review |
| `DELETE` | `/api/transactions/:id` | Delete a draft |
| `POST` | `/api/transactions/:id/cancel` | Withdraw a draft or pending request |
| `POST` | `/api/transactions/:id/approve` | Approve, with an optional `note` |
| `POST` | `/api/transactions/:id/reject` | Reject, with a `reason` |
| `POST` | `/api/transactions/:id/reverse` | Reverse a completed row |
| `GET` | `/api/transactions` | Ledger listing (see filters below) |
| `GET` | `/api/users/:id/transactions` | One account's ledger |

Listings accept `status` and `kind` (comma-separated for several), `user_id`,
`created_by`, `q` (reference, note, MFS number or account name), `from`/`to`
dates, `limit` and `offset`, and answer with `{ transactions, total, totals }`.

Send an `Idempotency-Key` header on a request to make a retry safe.

## Health

`GET /health` reports API and database connectivity.
