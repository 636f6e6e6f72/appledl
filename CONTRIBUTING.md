# Contributing

Issues and pull requests are welcome.

## Getting started

```sh
git clone https://github.com/636f6e6e6f72/appledl && cd appledl
make check      # gofmt, go vet, go test, go test -race, go build
```

`make check` needs nothing but Go 1.24+. Tests that need `ffmpeg` or `ffprobe` skip themselves when the tools are missing. Manual downloads need what the [README](README.md#requirements) lists; no Widevine device file is required because a public test device is built in (`WIDEVINE_DEVICE` overrides it).

## Live tests

The unit tests are offline. The network tests in `downloadlib/live_test.go` run only with the `live` build tag and a real Apple Music session token:

```sh
APPLE_MEDIA_USER_TOKEN=... go test -tags live ./downloadlib -run TestLive -v
```

## Pull requests

- Keep `make check` green and add a test for every behaviour change (table tests; `httptest` or the transport seam in `downloadlib/login_test.go` for HTTP code, no real network in unit tests).
- Follow the [Uber Go Style Guide](https://github.com/uber-go/guide/blob/master/style.md): context first, errors wrapped with `%w`, sentinel errors named `ErrX`, compile-time interface checks, and structured `zap` logging that never includes tokens, keys or passwords.
- Never commit credentials, session files, `.wvd` dumps of your own device, or downloaded audio.
- In the pull request, say what changed and how you verified it (commands run, output seen).
