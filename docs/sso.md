# Single sign-on

People can sign in to vigil through your identity provider instead of with a
password kept in vigil. Any provider that speaks OpenID Connect and publishes
a discovery document works. The provider's groups decide who is an admin.

Set it up under **Users → Single sign-on** (admins).

## What happens at a sign-in

1. The sign-in page shows **Sign in with …** next to the password form.
2. vigil sends the browser to the provider with the authorization code flow
   and PKCE (S256), a fresh `state` and a fresh `nonce`.
3. The provider sends the browser back to `/auth/oidc/callback`. vigil
   exchanges the code for tokens and checks the ID token: the signature
   against the provider's published keys, the issuer, the audience (and
   `azp` when there are several), the expiry, the issue time and the nonce.
   A sign-in must be finished in the browser that started it, within ten
   minutes.
4. vigil finds the account linked to that provider account (issuer and
   subject), or makes one, and sets its role from the groups.

An account from the provider has no password in vigil. Its name comes from
the claim you choose (`preferred_username` by default; the email and then a
made-up `sso-…` name are the fallbacks). A name that a password account
already has is never taken over: the provider's account gets `@` and the
provider's host name added. If the person is renamed at the provider, the
account in vigil keeps its first name.

vigil greets the person by the full name the provider sends (the `name`
claim), on the home page and in the sidebar; the Users list shows it next
to the user name. It is taken again at every sign-in, so a rename at the
provider shows at the next one.

A session from the provider lasts 24 hours (a password session lasts seven
days), so a change of groups at the provider counts at the next sign-in, no
later than a day after.

## Who gets in, and as what

- **Admins: members of** — group ids. A member of any of them is an admin.
- **Viewers: members of** — group ids. Empty lets everyone the provider
  signs in be a viewer; set, everyone else is refused.
- **Groups claim** — the claim in the ID token that lists the groups
  (`groups` by default). Add the scope that makes the provider send it under
  **Scopes and claims → Extra scopes**. vigil always asks for `openid`,
  `profile` and `email`: without them a provider sends neither a name nor an
  email, and the account gets a made-up `sso-…` name.

The role is set again at every sign-in. An admin cannot change it in vigil
(the Edit button is not shown for these accounts); take the person out of
the group at the provider instead. **Delete** ends an account's sessions
now; it is made again at the next sign-in if the provider still lets the
person in.

## Your own admin account stays

The provider is never the only way into vigil:

- Single sign-on can be set up only while there is an **admin account with
  a password of its own**, and it stops letting anyone in if there is none.
- That last password admin cannot be deleted or made a viewer, however many
  admins the provider gives you.
- The admin token still works as before, for the API and on a new server.

Keep that account's password somewhere safe: it is the way in when the
provider is down or misconfigured.

## Registering vigil at the provider

The Single sign-on panel shows the two addresses to give the provider, made
from the server's `external_url`:

| Setting at the provider | Value |
|---|---|
| Redirect URI | `https://vigil.example.com/auth/oidc/callback` |
| Back-channel logout URI | `https://vigil.example.com/auth/oidc/backchannel-logout` |
| Grant type | authorization code, with PKCE (S256) |
| Client authentication | `client_secret_basic` (or `client_secret_post`), or none for a public client |

The provider must be able to reach the back-channel logout address. When it
signs a person out it sends a logout token there, and vigil ends the
sessions that sign-in opened (or every session of that person, when the
token names no session). Without back-channel logout, sessions end when they
expire or when the account is deleted in vigil.

Then, in vigil:

- **Issuer** — exactly as the provider's discovery document names it,
  without `/.well-known/openid-configuration`. **Check** reads the document
  and says whether back-channel logout is supported. It must use `https`.
- **Client id** and **Button** — the text after "Sign in with".
- **Client secret** — kept in the [secret store](secrets.md), never in
  vigil's database: type it and vigil writes it there (by default at `sso`
  field `client_secret`), or choose a secret already there. A public client
  has none.

Every change asks for your password (an admin who signed in through the
provider in the last ten minutes is not asked): whoever sets the provider
decides who becomes an admin.

**Switch off** removes the button and signs out everyone who came through
the provider. Their accounts stay, unable to sign in, until you delete them.

## What is not done (yet)

- Roles other than admin and viewer from groups; the role of an account is
  for the whole server.
- Signing out at the provider when you sign out of vigil (RP-initiated
  logout): **Sign out** ends the vigil session only.
- Tokens from the provider for the API or the command line: use a
  [read-only token](api.md) for scripts.
