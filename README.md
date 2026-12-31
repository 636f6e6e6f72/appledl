# appledl

Download Apple Music songs, albums and playlists as full-length audio (`.m4a`, or MP3 with `--output-format mp3`).

`appledl` is a Go CLI (with a small sibling command, `musicdl`). It resolves public `music.apple.com` links, signs in to your own Apple Music subscription through the browser, and writes one audio file per track. The downloader is also a reusable Go package, [`github.com/636f6e6e6f72/appledl/downloadlib`](downloadlib).

## Requirements

- Go 1.24+ to build. macOS is the tested platform; Linux is untested.
- [Bento4](https://www.bento4.com/)'s `mp4decrypt` on `PATH` (`brew install bento4`).
- `ffmpeg` with `libmp3lame` on `PATH` (`brew install ffmpeg`) for `--output-format mp3`.
- An active Apple Music subscription for real downloads. Resolving titles and playlists needs no account.
- No Widevine device file is needed: a public Android L3 test device is built into the binary. Set `WIDEVINE_DEVICE=/path/to/device.wvd` to use your own ([Widevine device](#widevine-device)).

## Install

With Go 1.24 or newer (once the repository is pushed to GitHub at this path):

```sh
go install github.com/636f6e6e6f72/appledl@latest              # appledl
go install github.com/636f6e6e6f72/appledl/cmd/musicdl@latest   # optional: musicdl
```

Or build from a clone:

```sh
git clone https://github.com/636f6e6e6f72/appledl && cd appledl
make build            # builds ./appledl and ./musicdl
```

The example below assumes you are in the repository directory after `make build` (an installed `appledl` works the same from anywhere).

## Example: one song, start to finish

This is the whole flow on a fresh machine. It downloads "Man I Need" by Olivia Dean.

**1. Run `appledl` with the song link.** No session is saved yet, so it stops and tells you to sign in:

```sh
$ ./appledl "https://music.apple.com/us/album/man-i-need/1817609404?i=1817609509"
appledl: unauthenticated: no saved Apple Music session, run `appledl login` to sign in
```

**2. Log in once.** This opens your default browser. Sign in with your Apple ID and approve the two-factor prompt; when Apple sends you back, the browser tab says "Signed in. You can close this tab and return to Terminal."

```sh
$ ./appledl login
Sign in to Apple Music in your browser.
  If a browser window does not open, visit: http://127.0.0.1:59843/
  Sign in with your Apple ID, then click Continue/Approve if Apple asks.
Logged in to Apple Music (storefront US).
Session saved to /Users/you/Library/Application Support/appledl/session.json
```

**3. Run the same download command again.** Now it downloads the full song and writes the file into the current directory:

```sh
$ ./appledl "https://music.apple.com/us/album/man-i-need/1817609404?i=1817609509"
[1/1] DOWNLOAD
Artist: Olivia Dean
Title: Man I Need
URL: https://music.apple.com/us/album/man-i-need/1817609404?i=1817609509
Status: Success

========== Summary ==========
Playlists processed: 0
Songs discovered:    1
Duplicates skipped:  0
Downloaded successfully: 1
Failed:              0
Audio downloaded:    5855651 B
Runtime:             2.3s
=============================

$ ls -lh "Olivia Dean - Man I Need.m4a"
-rw-r--r--@ 1 you  staff  5.6M Dec 31 14:30 Olivia Dean - Man I Need.m4a
```

**4. Want an MP3 instead?** Add `--output-format mp3` (and `--out` to pick the folder):

```sh
$ ./appledl --output-format mp3 --out ./music "https://music.apple.com/us/album/man-i-need/1817609404?i=1817609509"
[1/1] DOWNLOAD
Artist: Olivia Dean
Title: Man I Need
URL: https://music.apple.com/us/album/man-i-need/1817609404?i=1817609509
Status: Success

========== Summary ==========
...
Downloaded successfully: 1
Failed:              0
Audio downloaded:    7363284 B
...

$ ls ./music
Olivia Dean - Man I Need.mp3
```

Other ways to call the same command:

```sh
./appledl --out ~/Music "$song"                    # save the .m4a in another folder
./appledl --concurrency 3 --out ~/Music "$album"   # a whole album, 3 downloads at a time
./appledl --out ~/Music "$playlist"                # a playlist
./appledl file urls.txt                             # one link per line; "-" reads stdin
```

The optional `song`, `album`, `playlist` and `file` words before the argument check the kind of link (or force a file), e.g. `./appledl album "$album"`, `./appledl file urls.txt`. A file holds one link per line (plain text, M3U/M3U8, CSV, JSON, JSONL or Apple XML exports); `-` reads standard input.

## Signing in

`appledl login` starts a small local web server, opens your default browser on Apple's MusicKit sign-in page, waits for Apple's redirect, and saves the resulting `media-user-token` to `~/Library/Application Support/appledl/session.json` (mode `0600`). Nothing is typed into the terminal. Later downloads read that file.

- `APPLE_MEDIA_USER_TOKEN` in the environment takes precedence over the saved session. Export it to skip `appledl login`, or to use a token copied from the `media-user-token` cookie on music.apple.com.
- `--session PATH` reads or writes a session file somewhere else.
- If Apple rejects the saved session, downloads again report `unauthenticated`. Run `appledl login` to replace it.
- `appledl` never opens the browser on its own mid-download; that is `appledl login`'s job.

## Flags

| Flag | Default | Meaning |
| --- | --- | --- |
| `--out DIR` | `.` | directory for downloaded audio files |
| `--output-format m4a\|mp3` | `m4a` | `mp3` converts each download to 320 kbps MP3 and removes the intermediate `.m4a` (needs `ffmpeg`) |
| `--concurrency N` | `1` | parallel downloads (1-256) |
| `--downloader apple\|mock` | `apple` | `mock` simulates the downloads without network or files (the default with `--offline`) |
| `--session PATH` | `~/Library/Application Support/appledl/session.json` | where the session is stored |
| `--format text\|jsonl` | `text` | stdout format; with `jsonl` the summary goes to stderr |
| `--unique` | off | skip repeated song IDs |
| `--offline` | off | take titles and URLs from the input records without HTTP |
| `--timeout DUR` | `15s` | HTTP timeout per attempt |
| `--verbose` | off | log debug details (structured, via zap) to stderr |
| `--latency DUR` | `0` | mock only: simulated delay per song |

Files are named `<Artist> - <Title>.m4a` (or `.mp3`). Tracks that fail are reported with their reason and do not stop the rest.

Exit codes: `0` success, `1` processing or input errors (including `unauthenticated`), `2` usage errors, `130` interrupted.

## Logging

Diagnostics use [zap](https://github.com/uber-go/zap) on stderr:

- Errors and warnings are always logged as structured records, e.g. a failed track logs `download failed` with `song_id`, `artist`, `title`, `url` and `error` fields, and the same reason appears under `Status: Failed` in the output. Input errors log `cannot load input` / `cannot resolve input entry`.
- `--verbose` lowers the level to debug, adding sign-in source, playlist fallback, segment progress, license fallback, key unwrapping, prefetch re-keying and the final file paths.
- Secrets (tokens, keys, challenges) are never logged.
- The library logs through `Session.Logger` (a `*zap.Logger`; nil discards logs).

## Privacy and security

`appledl` talks only to Apple and stores only what it needs to download. There is no telemetry, analytics, update check or third-party service.

- **Where the Apple Music token goes.** The `media-user-token` (from `appledl login`, `musicdl login` or `APPLE_MEDIA_USER_TOKEN`) is sent only to `amp-api.music.apple.com` and `play.itunes.apple.com` as request headers.
- **What is stored on disk.** `appledl login` and `musicdl login` write the token to `~/Library/Application Support/appledl/session.json` with mode `0600` (directory `0700`); `--session PATH` puts it elsewhere. Nothing is written into the repository or the output folder except the audio files. Delete that file to sign out.
- **Browser sign-in.** `appledl login` runs a small web server bound to `127.0.0.1` on a random port, alive only while you sign in. The browser visits Apple's real sign-in pages (`authorize.music.apple.com` → `activate.apple.com` → `idmsa.apple.com`); Apple redirects back with the token in the URL fragment, and the local page posts it to the local server. No password ever passes through `appledl`.
- **Apple ID password.** Only `musicdl login --no-browser` (or `APPLE_ID` / `APPLE_PASSWORD` in the environment) uses one. It is posted once to `idmsa.apple.com`, never stored and never logged.
- **Widevine device.** By default the public test device built into the binary is used. If you set `WIDEVINE_DEVICE`, that file is read locally instead. Only the device's client ID (a certificate) is sent, inside the license request to `play.itunes.apple.com`; the RSA private key stays on the machine and only signs that request.
- **Logs.** No token, key, password or challenge is logged, with or without `--verbose`.
- **External programs.** `mp4decrypt` for decryption and, for MP3 output, `ffmpeg` on a local file with `-protocol_whitelist file`. Nothing else is executed.
- **Network hosts.** `music.apple.com` (public catalog pages), `amp-api.music.apple.com` (catalog and account API), `play.itunes.apple.com` (license exchange), `idmsa.apple.com` and `authorize.music.apple.com` (sign-in), plus the media URLs Apple's API returns (`*.itunes.apple.com` and similar Apple domains).
- **Test device.** `downloadlib/testdata/default.wvd` is the public Android L3 dump that [gamdl](https://github.com/glomatico/gamdl) ships as its default device (dumped from an Android Studio virtual device). It is embedded in the binary and used when `WIDEVINE_DEVICE` is unset; it is not tied to any Apple ID or to this project.

Found a security problem? Please report it privately as described in [SECURITY.md](SECURITY.md).

## Widevine device

Audio is encrypted as Widevine L3. A `.wvd` file is a client ID plus an RSA private key lifted from an Android Widevine L3 CDM (the pywidevine format). It is not tied to an Apple ID: one device works for every account.

**You normally do not need one.** A public Android L3 test device (`downloadlib/testdata/default.wvd`, the one [gamdl](https://github.com/glomatico/gamdl) ships) is embedded in the binary and used automatically. To use a different device, point `WIDEVINE_DEVICE` at your own `.wvd` file; nothing else changes. `downloadlib.DefaultDevice`, `LoadDevice` and `ParseDevice` read both the `WVD` container format and the older protobuf form.

If you want to dump your own:

1. From an Android emulator: create an AVD with a Google APIs or Google Play image, install a Widevine dumper APK, run it and `adb pull` the resulting `device.wvd`.
2. Or from an Android phone with USB debugging on.
3. Or use a publicly posted dump; widely used client IDs can get throttled.

On macOS an iPhone cannot produce one: iOS uses FairPlay, not Widevine.

## How it works

1. `appledl` reads the public `music.apple.com` page to get each track's catalog ID, title, artist and share URL. Albums and playlists are expanded in order.
2. For each track it asks the catalog API for the HLS stream, downloads the init segment and media segments, and joins them into a fragmented MP4.
3. Apple's enhanced-HLS AAC streams are `cbcs` with a constant IV and two sample descriptions: the first fragment uses a fixed public "prefetch" key and the rest use the licensed content key. `downloadlib` re-keys the prefetch samples so `mp4decrypt` can handle the track with one key.
4. The content key comes from Apple's license endpoint: a Widevine `LicenseRequest` signed with the device key (RSA-PSS, SHA-1) is answered with a license whose key is encrypted under a session key. `downloadlib` unwraps it and runs `mp4decrypt` to produce the `.m4a`.
5. With `--output-format mp3`, `ffmpeg` converts the `.m4a` to a 320 kbps MP3 (metadata copied, original removed).

No Python or other external tool is used; the only external binaries are `mp4decrypt` and, for MP3, `ffmpeg`.

## musicdl command

`cmd/musicdl` is a second, flag-driven CLI built from the same module, library and session file. It takes URLs as arguments or from files, pauses between tracks, and can sign in with an Apple ID and password instead of a browser:

```sh
go install github.com/636f6e6e6f72/appledl/cmd/musicdl@latest   # or: make build (builds both)

./musicdl login --no-browser            # Apple ID + password + two-factor code in the terminal
./musicdl -o ./music "https://music.apple.com/us/album/man-i-need/1817609404?i=1817609509"
./musicdl -f urls.txt --delay 2s        # one URL per line; "-" reads stdin
```

Any login (`appledl login` or `musicdl login`) is shared: both read and write `~/Library/Application Support/appledl/session.json`, and both honor `APPLE_MEDIA_USER_TOKEN` and (optionally) `WIDEVINE_DEVICE`. `musicdl --help` lists every flag.

## Library

`github.com/636f6e6e6f72/appledl/downloadlib` has no dependencies beyond `go.uber.org/zap` and the standard library.

```go
import (
    "context"
    "os"

    "github.com/636f6e6e6f72/appledl/downloadlib"
)

sess, err := downloadlib.NewSession(ctx, os.Getenv("APPLE_MEDIA_USER_TOKEN"))
if err != nil {
    return err
}
// Built-in public test device; LoadDevice(path) uses your own .wvd instead.
dev, err := downloadlib.DefaultDevice()
if err != nil {
    return err
}
sess.Device = dev
sess.Logger = logger // optional *zap.Logger

// Look up a song without downloading it.
song, err := sess.Lookup(ctx, "https://music.apple.com/us/album/man-i-need/1817609404?i=1817609509")
// Download it to ./<Artist> - <Name>.m4a (or pass a file or directory to DownloadTo).
path, err := sess.Download(ctx, "https://music.apple.com/us/album/man-i-need/1817609404?i=1817609509")
```

Main entry points:

- Sessions: `NewSession(ctx, mediaUserToken)`, `Login(ctx, email, password, codeFn)` (Apple ID password + two-factor flow), `BrowserLogin(ctx)` (browser sign-in), `LoadSession(path)` / `SaveSession(path, sess)` / `DefaultSessionPath()`, `(*Session).Account(ctx)`.
- Catalog: `Lookup` (one song), `LookupAlbum` (all tracks of an album), `ParsePageURL`.
- Downloads: `(*Session).Download`, `DownloadTo`, `DownloadSong`; `DefaultDevice` (built-in Widevine device), `LoadDevice` / `ParseDevice` (your own `.wvd`); `ErrNoHLS`, `ErrNoWidevineKey`.
- Parsers: `ParseMasterPlaylist`, `ParseMediaPlaylist`, `ParsePSSH`, `ParseLicenseResponse`, `BuildLicenseRequest`.

A `Session` is safe to share between goroutines, so one session can serve several download workers.

## Development

```sh
make check     # gofmt, go vet, go test, go test -race, go build
```

Unit tests are offline. Live tests hit Apple and need a real session:

```sh
APPLE_MEDIA_USER_TOKEN=... go test -tags live ./downloadlib -run TestLive -v
```

Contributions are welcome; see [CONTRIBUTING.md](CONTRIBUTING.md) for the workflow and style.

## Notes and limitations

- Some catalog entries are not streamable (Apple returns no HLS URL, usually only a preview). Those tracks fail with `song has no HLS stream URL`; look for another release of the same recording.
- Apple changes these private web endpoints from time to time; the code follows what the MusicKit web player does today.
- Downloading uses your own Apple Music subscription and a Widevine L3 device; use it for personal, licensed listening and mind Apple's terms.
- Not affiliated with, or endorsed by, Apple Inc. Apple Music is a trademark of Apple Inc.

## License

[MIT](LICENSE)
