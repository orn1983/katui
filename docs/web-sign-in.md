# Katui Web sign-in

Use this mode when people share one Katui Web instance and each person has
their own Kafka login. For a personal instance, `./bin/katui-web` still reads
your local Katui profiles.

## Connect

1. Open Katui and sign in through your identity provider.
2. Name the connection and enter the bootstrap brokers as comma-separated
   `host:port` pairs. Choose SCRAM-SHA-512, SCRAM-SHA-256, PLAIN or mutual TLS.
3. For a private CA, select its PEM bundle under **TLS certificates**. This
   bundle replaces the system roots for this connection. Mutual TLS requires
   a PEM client certificate and matching unencrypted PEM private key.
4. Choose **Connect**. The default keeps credentials in the active session.
   On a private device, check **Save credentials on this device** before
   connecting to reuse the profile after signing in again.

One login has one active Kafka connection. Open another tab to **Resume** it.
**Disconnect** closes that connection in all tabs and returns to the picker.
**Forget** removes a saved profile. **Sign out** closes the Katui session.
Your identity provider may still have an active single sign-on session.

## Configure sign-in

Register a confidential web application with an OpenID Connect provider.
For Microsoft Entra, use a single-tenant [app registration](https://learn.microsoft.com/en-us/entra/identity-platform/quickstart-register-app)
and a [Web redirect URI](https://learn.microsoft.com/en-us/entra/identity-platform/how-to-add-redirect-uri)
of `https://katui.example.org/oidc/callback`. Replace the hostname with
your own. Use the tenant GUID for discovery.

To restrict access, define an [app role](https://learn.microsoft.com/en-us/entra/identity-platform/howto-add-app-roles-in-apps)
with value `Katui.User` and assign it to the intended users or groups.
`--oidc-role` checks for an exact match in the ID token's `roles` array.
Omitting it admits anyone who can sign in to this application through the
configured issuer.

Provide `KATUI_OIDC_CLIENT_SECRET` through the process environment. Use a
separate, stable random value of at least 32 bytes for `KATUI_DEVICE_KEY`
to keep saved connections usable across client secret rotations. If omitted,
Katui uses the OIDC client secret. Changing the effective key makes existing
device profiles inaccessible.

```sh
make web
./bin/katui-web \
  --listen 127.0.0.1:8080 \
  --public-url https://katui.example.org \
  --oidc-issuer "https://login.microsoftonline.com/${TENANT_ID}/v2.0" \
  --oidc-client-id "$CLIENT_ID" \
  --oidc-role Katui.User \
  --allow-broker kafka.example.org:9093 \
  --allow-broker broker-1.example.org:9093 \
  --allow-broker broker-2.example.org:9093
```

- Serve the app at the root of a dedicated HTTPS origin. Put TLS termination
  in front of the HTTP listener, preserve the public Host header, and keep
  the listener private. Avoid logging cookies, callback queries or request
  bodies. Use one instance because sign-in state and connections live in memory.
- Allow every bootstrap and advertised broker address explicitly. Katui
  checks the exact host and port on every dial. Restrict outbound networking
  to trusted destinations too. Kafka must verify users and enforce ACLs.
- Only verified TLS connections are accepted. Kafka credentials and any
  client key pass through the trusted Katui process. No server profile,
  local config path, insecure TLS option or payload disk cache is available.
  Add `--enable-produce` or `--enable-admin` only for the write features you
  want to expose. Kafka checks the connected user's permissions.
- Sessions expire at the ID token's expiry or eight hours, whichever comes
  first. Closing a tab leaves the session available until sign-out or
  expiry. A restart ends all sessions.
- Saved connections use browser storage with a non-exportable key and an
  account-specific secret. Anyone with access to the active browser session
  can use those connections. Separately remembered Protobuf schemas are
  ordinary browser data. Avoid saving either on shared devices.
