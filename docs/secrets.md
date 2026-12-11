# Secrets

vigil can read the secrets it needs from an **OpenBao** or **Vault** you
already run (both speak the same API). So far that is the AI provider's key
for [explanations](home.md#ai-explanations), the
[SMTP relay's password](email.md), the Telegram bot token for
[on-call pages](alerts.md#paging-the-person-on-call), and the tokens,
webhook URLs and passwords of
[alert contacts](alerts.md#secrets-from-the-secret-store).

vigil logs in with an AppRole (or a token) of its own and reads one KV
mount. Everything is set up in the interface, under **Secrets** (admins).

## What to create in OpenBao

A KV v2 mount for vigil, a policy that may read it, and an AppRole with
that policy. As an admin of your OpenBao (`bao`; with Vault the same
commands start with `vault`):

```bash
bao secrets enable -path=vigil kv-v2
```

```bash
bao policy write vigil - <<'EOF'
path "vigil/data/*"     { capabilities = ["read"] }
path "vigil/metadata/*" { capabilities = ["read", "list"] }
EOF
```

```bash
bao auth enable approle
```

```bash
bao write auth/approle/role/vigil token_policies=vigil token_ttl=1h token_max_ttl=24h
```

```bash
bao read auth/approle/role/vigil/role-id
```

```bash
bao write -f auth/approle/role/vigil/secret-id
```

The last two give the `role_id` and the `secret_id` that vigil's
**Secrets** page asks for. Then put the AI key in (it is read from standard
input, so it stays out of your shell history):

```bash
bao kv put vigil/anthropic api_key=-
```

Notes:

- **Leave out `secret_id_ttl` and `secret_id_num_uses`** (or set them to
  0), or vigil cannot log in again once the secret_id has expired or been
  used up, for example after a restart. vigil renews its token by itself
  and logs in again when the token reaches its maximum age.
- The `list` capability is optional: with it, the page offers the secrets
  under the mount to pick from; without it, you type the path.
- vigil writes only when you type the SMTP password on the **Email** page
  ([Email](email.md#the-password-lives-in-your-secret-store)), or move or
  type a contact's secret under **Alerts → Contacts & routing → Secrets in
  contacts** (by default under `alerts/`). For that it needs `create`,
  `update` and `read` on those secrets, for example:

  ```bash
  bao policy write vigil - <<'EOF'
  path "vigil/data/*"        { capabilities = ["read"] }
  path "vigil/metadata/*"    { capabilities = ["read", "list"] }
  path "vigil/data/smtp"     { capabilities = ["create", "update", "read"] }
  path "vigil/data/alerts/*" { capabilities = ["create", "update", "read"] }
  EOF
  ```

  Reading is all it needs otherwise; contacts can name secrets you put
  there yourself (`bao kv put vigil/alerts/telegram bot_token=-`).
- With a token instead of an AppRole, give vigil a renewable one (a
  periodic token is best). A token that cannot be renewed raises the alert
  `SecretStoreLoginExpiring` three days before it expires.

## Setting it up in vigil

1. **Secrets → Set up a secret store…**: the address (as vigil's server
   reaches it, e.g. `https://bao.example.com:8200`), the KV mount (`vigil`),
   AppRole with its `role_id` and `secret_id` (or a token), and the
   store's CA certificate if it is not signed by an authority the server
   trusts. **Test** logs in and shows the KV version, the policies, how
   long the login lives, and whether vigil may list and read.
2. **Test and save** asks for your password again (or the admin token, if
   you signed in with it).
3. In the table below, **Choose…** next to *AI provider key*: the secret's
   path under the mount (`anthropic`) and the field in it (`api_key`).
   **Test** reads it again and asks the provider whether it accepts the key
   (listing its models, which costs nothing).

For the AI key to come from the store, the server config's `ai` section
must not have `api_key_file`; the rest of that section (provider, model,
budget) stays in the config file:

```yaml
ai:
  provider: anthropic
  monthly_budget: 20
  data: [logs]
```

## How vigil keeps it

- The `secret_id` (or token) is kept in vigil's database **encrypted**
  (AES-256-GCM) with a key in `secrets.key` next to it in `data_dir` (mode
  0600). A copy of the database alone reveals nothing; back up and protect
  the key file accordingly.
- The saved `secret_id` is only reused for the **same address and login**.
  Change the address, the role or the CA, and it has to be entered again:
  otherwise someone with an admin session could point vigil at a server of
  their own and collect its login.
- Values are kept **in memory only** and read again every five minutes. No
  API answers with a value; the page shows whether it is there, its version
  and its last four characters.
- **When the store does not answer** (sealed, down, login refused) vigil
  goes on with the values it read last and raises `SecretStoreDown` after
  five minutes. A value it never read (for example right after a restart
  while the store is sealed) is missing until the store answers again; for
  the AI key that means Explain fails and everything else works; for an
  alert contact, that integration is left out until the store answers
  ([details](alerts.md#secrets-from-the-secret-store)).
- The secrets alert contacts name are read again **every minute**, past
  the five-minute cache, and the alerting configuration is applied again
  when one changed.
- `vigil_secret_store_up` (1 or 0) and
  `vigil_secret_store_token_expiry_seconds` (how long vigil's login has
  left) are in the metric store, and, while contacts name secrets,
  `vigil_contact_secrets_unreadable` (secrets the store answers for but
  will not give) and `vigil_contact_integrations_left_out`.

## Not yet

- Setting values from vigil other than the SMTP password and the alert
  contacts' secrets, and other stores than OpenBao and Vault.
- Keeping a value across a restart while the store is down: values are
  never written to disk, so contacts that need one wait for the store
  (use `_file` for a contact that must work even then).
