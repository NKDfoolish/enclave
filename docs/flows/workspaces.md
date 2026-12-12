# Workspace flows (members, invitations, AI settings)

A workspace is the tenant: every document, conversation and model call belongs to one. Roles
(`admin`, `staff`, `client`) belong to a membership, not to a user, and are read from Postgres
on every request (flow 8). Tables: [workspaces](../database.md#workspaces),
[memberships](../database.md#memberships), [invitations](../database.md#invitations),
[workspace_ai_settings](../database.md#workspace_ai_settings). Index of all flows: [README.md](README.md).

| Action | admin | staff | client |
|---|---|---|---|
| Open the workspace | yes | yes | yes |
| List members | yes | yes | 403 |
| Invite, list or revoke invitations, change roles, remove members | yes | 403 | 403 |
| View AI settings | yes | yes | 403 |
| Change AI settings | yes | 403 | 403 |

A caller who is not a member gets 404 for every action, so outsiders cannot tell that the
workspace exists. Rules: `workspace/domain/domain.go` (`Can*` methods on `Role`).

- [11. Create workspace](#11-create-workspace)
- [12. List and open workspaces](#12-list-and-open-workspaces)
- [13. List members](#13-list-members)
- [14. Invite a member](#14-invite-a-member)
- [15. List and revoke invitations](#15-list-and-revoke-invitations)
- [16. Accept an invitation](#16-accept-an-invitation)
- [17. Change role or remove a member](#17-change-role-or-remove-a-member)
- [18. View and change AI settings](#18-view-and-change-ai-settings)

---

### 11. Create workspace

`workspace/app/service.go` (`CreateWorkspace`), `workspace/infra/postgres.go`.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant PG as Postgres

    B->>API: POST /v1/workspaces {name}
    API->>API: trim name, 1–100 characters (else 400 invalid_input)
    API->>PG: BEGIN
    API->>PG: INSERT workspaces
    API->>PG: INSERT memberships (caller, role admin)
    API->>PG: COMMIT — a workspace never exists without an admin
    API-->>B: 201 {id, name, role: admin}
```

### 12. List and open workspaces

`workspace/app/service.go` (`ListWorkspaces`, `GetWorkspace`). Both read through `memberships`,
so a user only ever sees workspaces they belong to, each with their own role.

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant PG as Postgres

    B->>API: GET /v1/workspaces
    API->>PG: SELECT w.*, m.role FROM memberships m JOIN workspaces w WHERE m.user_id = caller ORDER BY name
    API-->>B: 200 {workspaces: [{id, name, role, created_at}]}
    B->>API: GET /v1/workspaces/{ws}
    API->>PG: same join WHERE m.workspace_id = ws AND m.user_id = caller
    alt no row (not a member, or no such workspace)
        API-->>B: 404 not_found
    else
        API-->>B: 200 {id, name, role, created_at}
    end
```

### 13. List members

`workspace/app/service.go` (`ListMembers`).

```mermaid
sequenceDiagram
    autonumber
    participant B as Browser
    participant API as Core API
    participant PG as Postgres

    B->>API: GET /v1/workspaces/{ws}/members
    API->>PG: caller's role
    alt not a member
        API-->>B: 404
    else client
        API-->>B: 403 — clients do not see who else is in the workspace
    else admin or staff
        API->>PG: SELECT u.id, u.email, u.display_name, m.role, m.created_at FROM memberships JOIN users
        API-->>B: 200 {members: [...]}
    end
```

### 14. Invite a member

`workspace/app/service.go` (`Invite`), `internal/platform/securetoken`.

```mermaid
sequenceDiagram
    autonumber
    participant A as Admin's browser
    participant API as Core API
    participant PG as Postgres

    A->>API: POST /v1/workspaces/{ws}/invitations {email, role}
    API->>PG: caller's role — must be admin (staff/client 403, outsider 404)
    API->>API: validate email and role
    API->>PG: is this email already a member?
    alt already a member
        API-->>A: 409 already_member
    end
    API->>API: random 128-bit token, keep only SHA-256(token)
    API->>PG: BEGIN, close expired open invitations for this email
    API->>PG: INSERT invitations (token_hash, expires in 7 days), COMMIT
    alt an open invitation already exists (partial unique index)
        API-->>A: 409 invitation_pending
    else
        API-->>A: 201 {invitation, token, accept_url: "/#accept=TOKEN"}
    end
    Note over A: The admin shares the link. The token sits after "#", so browsers never send it to any server log.
```

### 15. List and revoke invitations

`workspace/app/service.go` (`ListInvitations`, `RevokeInvitation`). Admin only. Revoking keeps
the row (with `revoked_at`) as a record; the partial unique index then allows a new invitation
for the same email.

```mermaid
sequenceDiagram
    autonumber
    participant A as Admin's browser
    participant API as Core API
    participant PG as Postgres

    A->>API: GET /v1/workspaces/{ws}/invitations
    API->>PG: caller must be admin
    API->>PG: SELECT ... WHERE workspace_id AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > now
    API-->>A: 200 {invitations: [...]} — never the token, it was not stored
    A->>API: DELETE /v1/workspaces/{ws}/invitations/{inv}
    API->>PG: caller must be admin
    API->>PG: UPDATE invitations SET revoked_at = now WHERE workspace_id AND id AND still open
    alt 0 rows (unknown, other workspace, already accepted or revoked)
        API-->>A: 404 not_found
    else
        API-->>A: 204 — the link stops working at once (flow 16 checks revoked_at)
    end
```

### 16. Accept an invitation

`web/static/app.js` (`readInviteToken`), `workspace/app/service.go` (`AcceptInvitation`).

```mermaid
sequenceDiagram
    autonumber
    participant B as Invitee's browser
    participant API as Core API
    participant PG as Postgres

    B->>B: open /#accept=TOKEN — read the token, remove it from the address bar
    B->>API: log in or register (flows 5 and 6) with the invited email
    B->>API: POST /v1/invitations/accept {token}
    API->>PG: SELECT invitation by SHA-256(token)
    alt not found, expired, revoked or already accepted
        API-->>B: 404 invitation_invalid
    else logged-in email differs from the invited email
        API-->>B: 403 invitation_email_mismatch
    else
        API->>PG: BEGIN
        API->>PG: UPDATE invitations SET accepted_at WHERE id AND still open RETURNING workspace, role
        Note right of PG: Only one of two concurrent accepts can match "still open".
        API->>PG: INSERT memberships (user, role)
        API->>PG: COMMIT
        API-->>B: 200 {workspace, role}
    end
```

### 17. Change role or remove a member

`workspace/infra/postgres.go` (`ChangeRole`, `RemoveMember`, `lockMember`),
`workspace/domain/domain.go` (`CheckAdminRemains`).

```mermaid
sequenceDiagram
    autonumber
    participant A as Admin's browser
    participant API as Core API
    participant PG as Postgres

    A->>API: PATCH /v1/workspaces/{ws}/members/{user} {role} (or DELETE)
    API->>PG: caller must be admin
    API->>PG: BEGIN
    API->>PG: SELECT workspace FOR UPDATE — serialise role changes in this workspace
    API->>PG: target's current role, number of admins
    alt target is not a member
        API->>PG: ROLLBACK
        API-->>A: 404 not_found
    end
    API->>API: domain.CheckAdminRemains
    alt would leave no admin
        API->>PG: ROLLBACK
        API-->>A: 409 last_admin
    else
        API->>PG: UPDATE / DELETE membership, COMMIT
        API-->>A: 204
    end
    Note over API,PG: Roles are read on every request, so the change applies to the target's very next request, even with a valid token. Earlier answers the target can no longer read are hidden (flow 46).
```

### 18. View and change AI settings

`api/internal/workspace/{domain,app,infra,transport}/ai.go`. The Core API owns the setting; the
gateway reads it on every call, so a change applies to the next model call (flow 29). The same
row holds `mcp_clients_allowed` (Part 6), which the `mcpaccess` context reads on every MCP call
(flows 52–55).

```mermaid
sequenceDiagram
    autonumber
    participant B as Admin's browser
    participant API as Core API
    participant PG as Postgres
    participant GW as LLM Gateway

    B->>API: GET /v1/workspaces/{ws}/ai-settings
    API->>PG: caller's role — admin or staff (client 403, outsider 404)
    API->>PG: SELECT sum(cost_microusd) FROM llm_usage since the 1st of the month (UTC)
    API->>PG: SELECT external_providers, mcp_clients_allowed, redact_pii, monthly_budget_microusd, updated_at FROM workspace_ai_settings
    API-->>B: 200 {external_providers ([] when no row), mcp_clients_allowed (false when no row),<br/>redact_pii (true when no row), monthly_budget_microusd (null = no cap),<br/>spent_this_month_microusd, available_external_providers, updated_at}
    B->>API: PUT /v1/workspaces/{ws}/ai-settings {"external_providers": ["nvidia"], "mcp_clients_allowed"?: true, "redact_pii"?: false, "monthly_budget_microusd"?: 5000000 or null}
    API->>PG: caller's role
    alt not a member
        API-->>B: 404
    else staff or client
        API-->>B: 403
    end
    API->>API: every name a known external provider? sort, remove duplicates — else 400
    API->>API: budget a whole number from 0 to 10^12, or null — else 400
    API->>PG: current settings and spend (fields the request omits are kept)
    API->>PG: INSERT ... ON CONFLICT (workspace_id) DO UPDATE external_providers, mcp_clients_allowed, redact_pii, monthly_budget_microusd, updated_by, updated_at
    API-->>B: 200 {external_providers, mcp_clients_allowed, redact_pii, monthly_budget_microusd, spent_this_month_microusd, available_external_providers, updated_at}
    Note over GW,PG: Next model call for this workspace: the gateway reads the new list, so nvidia routes become usable (or, after removal, are skipped at once), and the budget applies (flow 71). Next MCP call: a token works only while mcp_clients_allowed is true.
```
