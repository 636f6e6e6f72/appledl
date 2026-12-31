# Security

## Reporting a vulnerability

Please report security problems privately: on GitHub, open the repository's **Security** tab and choose **Report a vulnerability** (Security Advisories) instead of a public issue. Include the commit or version, the command you ran and what you observed.

## What appledl keeps and sends

The [Privacy and security](README.md#privacy-and-security) section of the README is the full story. In short:

- **Apple Music token** (`media-user-token`, from `appledl login`, `musicdl login` or `APPLE_MEDIA_USER_TOKEN`): stored only in `~/Library/Application Support/appledl/session.json` (mode `0600`) or the `--session` path, and sent only to `amp-api.music.apple.com` and `play.itunes.apple.com`.
- **Apple ID password**: used only by `musicdl login --no-browser` (or `APPLE_ID` / `APPLE_PASSWORD`); posted once to `idmsa.apple.com`, never stored or logged.
- **Widevine device** (`WIDEVINE_DEVICE`, optional): when unset, the public test device embedded in the binary is used. A configured file is read locally; only the client ID goes to `play.itunes.apple.com` in the license request, never the private key.
- **Network**: Apple hosts only, plus the media URLs Apple's API returns. No telemetry or third-party services.
- **External programs**: `mp4decrypt` and, for MP3 output, `ffmpeg` (local file input only via `-protocol_whitelist file`).
- **Bundled test device**: `downloadlib/testdata/default.wvd` (embedded in the binary as the default) is a public Android L3 dump from the gamdl project, not a personal credential.

The project is pre-1.0; fixes land on `main` and the latest release is the supported version.
