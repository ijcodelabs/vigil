# Email

vigil can send email of its own through an SMTP relay you name: for now a
test message, later the status page's subscribers and on-call pages.
Alerts are not affected; they go through the contacts on the Alerts page
(Alertmanager's email receivers keep their own settings).

Set it up under **Email** (admins).

## The relay

- **Relay host and port**: `smtp.example.com`, port 587 with STARTTLS, 465
  with TLS from the start, or 25 without encryption for a relay on your own
  network that needs no login.
- **From**: the sender, `vigil <vigil@example.com>` or a bare address. The
  relay may only accept addresses it is allowed to send for.
- **Login**: the username, when the relay asks for one.
- **More > EHLO name**: the name vigil gives the relay. Some relays want the
  host's real name; empty is `localhost`.

**Send a test message** sends one to the address you type and shows the
relay's answer when it refuses.

## The password lives in your secret store

The relay's password is never kept in vigil's database and never shown
again. It is kept in the [secret store](secrets.md) (OpenBao or Vault), so
set that up first. In the Email dialog either:

- **type it**: vigil writes it into the store, by default at `smtp` field
  `password` under vigil's mount. This needs write access for vigil's login
  (below); or
- **choose a secret that is already there**: put it in yourself and give
  vigil only read access.

```bash
bao kv put vigil/smtp password=-
```

The password is read from the store each time vigil sends (a value read
in the last few minutes is reused), and **Secrets** lists it as *SMTP
password* with whether it is there and its last four characters.

To let vigil write it, add to vigil's policy:

```bash
bao policy write vigil - <<'EOF2'
path "vigil/data/*"     { capabilities = ["read"] }
path "vigil/metadata/*" { capabilities = ["read", "list"] }
path "vigil/data/smtp"  { capabilities = ["read", "create", "update"] }
EOF2
```

Every save asks for your password (or the admin token): whoever can change
the relay's address could otherwise have vigil log in to a relay of theirs
with the stored password. Removing the email settings leaves the password
in the store.

A password is only sent over an encrypted connection (STARTTLS or TLS);
without encryption vigil refuses to log in, except to a relay on the same
machine.

## Not yet

- Status page subscriptions and on-call pages by email: they use these
  settings once they are built.
- HTML mail; vigil sends plain text.
