# Katui Web sign-in

Use this mode when people share one Katui Web instance and each person has
their own Kafka login. For a personal instance, `./bin/katui-web` still reads
your local Katui profiles.

## Connect

1. Open Katui. Sign in through your identity provider if prompted.
2. Pick a saved connection or choose **Import Katui config** (once) or
   **Link local config** (if available) and select `~/.config/katui/connections.json`.
   Choose a profile. The browser reads
   the file locally and sends only the selected connection when you press
   **Connect**. Select any referenced client config or PEM files separately.
   You can also name a connection, enter comma-separated `host:port` pairs
   and choose SCRAM-SHA-512, SCRAM-SHA-256, PLAIN or mutual TLS.
   If you omit a port, Katui uses 9092. The server must allow that exact
   host and port for the selected connection type.
3. For a private CA, select its PEM bundle under **TLS certificates**. This
   bundle replaces the system roots for this connection. Mutual TLS requires
   a PEM client certificate and matching unencrypted PEM private key.
4. Choose **Connect**. The default keeps credentials in the active session.
   On a private device, check **Save credentials on this device** before
   connecting to reuse the profile after signing in again.

Choose **Switch cluster** in the header or press **4**, then **c** with TUI
shortcuts enabled. Opening the picker stops this tab’s reader and clears
its buffered records. Pick another connection or use **Resume** to return.
The current cluster stays connected until the new login succeeds. Switching
closes the old workspace in every tab, including running readers.
If the network drops during a switch, use **Check connection** to confirm
which cluster is active without resubmitting your credentials.
**Disconnect** closes the active connection in all tabs and returns to the picker.
**Forget** removes a saved profile. **Sign out** closes the Katui session.
Your identity provider may still have an active single sign-on session.

### Link a local config

On a private device, **Link local config** lets Katui reopen the selected file
when the connection picker opens. Use **Reload** to read edits immediately.
If the browser asks for permission again, choose **Reconnect**. A one-time
import overrides the list for this visit and leaves the link intact.

Linking remembers a read-only file handle in this browser. Katui keeps links
separate by site and signed-in account. In Kafka-only mode, anyone using the
same browser profile can access the link. Only link files on sites you trust.
**Unlink** forgets the handle and clears the linked profiles from the picker.
To revoke site access, use your browser’s file permissions. Separately saved
connections remain available until you choose **Forget**.

## Audit logs

Katui Web writes one JSON event to stderr per API action, including reads,
downloads, reviews, writes and denied attempts. Logs include the verified
OIDC subject and username when available, the Kafka login or certificate
fingerprint, cluster, resource, status and outcome. Local mode identifies the
profile. Anonymous Kafka listeners have no individual Kafka identity.
Connection events include the selected `cluster_name` and safe bootstrap
`host:port` values even if the connection fails. `cluster_id` is recorded
only when the broker reports it.

Separate `katui-web kafka operation` events describe connection results,
inventory and configuration lookups, reader lifecycles, and confirmed
produce/admin submissions. Match them to HTTP actions by `request_id`.
For example, HTTP `submitted` on a reader command means it was queued for
execution; the Kafka events show whether that reader started reading,
completed, failed or was cancelled. These events describe logical
operations, not individual Kafka wire requests.

Restrict access to these logs. They can include topic names, group names,
ACL principals, partitions and offsets. Request bodies, record contents,
filter text and credentials are excluded. Check Kafka before retrying an
`uncertain` write. Browser-only actions and background samples are outside the
audit trail. Configure retention in your log collector.

## Kafka-only sign-in

On a trusted network, run the same web binary without an external identity
provider. Anyone who can reach the picker can attempt to log in to an
allowed broker. Use verified TLS, require Kafka authentication and enforce
Kafka ACLs. Configure the listener and reverse proxy as described below.

```sh
./bin/katui-web --kafka-only \
  --public-url https://katui.example.org \
  --allow-broker kafka.example.org:9093 \
  --allow-broker broker-1.example.org:9093
```

This mode requires an explicit flag and rejects OIDC settings and server
profiles. Connections expire after one hour or on **Disconnect**. Saved
profiles use an encrypted browser store. Anyone using that browser profile
can reuse them. OpenID Connect accounts have separate saved connections.

## Anonymous plaintext listeners

For a trusted internal Kafka cluster without authentication or encryption,
use `--allow-plaintext-broker internal.example.org:9092` for each permitted
bootstrap address. If Kafka advertises different listeners, append their
exact addresses to that bootstrap address in the same flag, for example
`--allow-plaintext-broker internal.example.org:9092,node1.example.org:9092,node2.example.org:9092`.
Enter just the first address in the picker, one per connection. Repeat the flag for
other bootstrap addresses. Keep `--allow-broker` for TLS listeners.
A host and port can appear in only one transport list. Katui never switches
to plaintext after a TLS failure.

Choose **Anonymous plaintext (no TLS)** in the picker or import a profile
without security settings. Browser traffic uses HTTPS. Kafka traffic is
unencrypted and Katui rejects credentials on these connections.

**Plaintext is read-only by default.** With `--kafka-only`, it stays read-only
and anyone who can reach the site can read records exposed anonymously.

With OIDC sign-in, set `KATUI_ENABLE_PLAINTEXT_WRITES=true` to extend
`--enable-produce`, `--enable-admin` or both to the listed plaintext listeners.
Every signed-in user shares the anonymous Kafka identity on those listeners.
Use authenticated listeners and Kafka ACLs for individual permissions.
Listing ACLs or SCRAM credentials on plaintext requires admin access.
Adding or rotating SCRAM passwords always requires TLS.

## OpenID Connect sign-in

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

With `--enable-admin`, all signed-in users can manage Kafka by default.
Set `--oidc-admin-role Katui.Admin` to restrict management to users whose ID
token also includes that exact role. For example, with `--oidc-role Katui.User`
administrators need both roles. Other users can still produce when
`--enable-produce` is set. The restriction applies to TLS and plaintext
connections. Kafka permissions still apply. Sign in again after role changes.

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

## Hosting either mode

- Serve the app at the root of a dedicated HTTPS origin. Put TLS termination
  in front of the HTTP listener, preserve the public Host header, and keep
  the listener private. Avoid logging cookies, callback queries or request
  bodies. Use one instance because sign-in state and connections live in memory.
- Allow every bootstrap and advertised broker address explicitly. Katui
  checks the exact host and port on every dial. Restrict outbound networking
  to trusted destinations too. Configure Kafka ACLs for each listener.
- Verified TLS is the default. Kafka credentials and any
  client key pass through the trusted Katui process. No server profile,
  local config path, insecure TLS option or payload disk cache is available.
  Add `--enable-produce` or `--enable-admin` only for the write features you
  want to expose. Kafka checks the connected user's permissions.
- OIDC sessions expire at the ID token's expiry or eight hours, whichever comes
  first. Closing a tab leaves the session available until sign-out or
  expiry. A restart ends all sessions.
- Saved connections use browser storage with a non-exportable key. OIDC adds
  an account-specific secret. Anyone with access to the active browser session
  can use those connections. Separately remembered Protobuf schemas are
  ordinary browser data. Avoid saving either on shared devices.
