package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCLI(t *testing.T) {
	const a = `{"title":"A","artist":"B","url":"https://music.apple.com/us/song/2?token=secret"}`
	const b = `{"title":"C","artist":"B","url":"https://music.apple.com/us/song/1"}`
	var out, diag bytes.Buffer
	code := run(t.Context(), []string{"--offline", "--format=jsonl", "--concurrency=2", "--unique", "--verbose"}, strings.NewReader(strings.Join([]string{a, b, a}, "\n")), &out, &diag)
	require.Zero(t, code)
	require.NotContains(t, out.String()+diag.String(), "secret")
	require.Contains(t, diag.String(), "Duplicates skipped:  1")
	rows := strings.Split(strings.TrimSpace(out.String()), "\n")
	require.Len(t, rows, 2)
	require.Contains(t, rows[0], `"id":"2"`)
	require.Contains(t, rows[1], `"id":"1"`)
	out.Reset()
	require.Equal(t, 0, run(t.Context(), []string{"--offline"}, strings.NewReader(strings.Join(rows, "\n")), &out, &diag))
	require.Contains(t, out.String(), "[2/2] MOCK DOWNLOAD")
	require.Equal(t, 1, run(t.Context(), []string{"--offline", "https://example.com", "-"}, strings.NewReader(a), &out, &diag))
	require.Contains(t, out.String(), "Mocked successfully: 1")
	require.Equal(t, 2, run(t.Context(), []string{"--concurrency=0"}, strings.NewReader(a), &out, &diag))
	require.Equal(t, 2, run(t.Context(), []string{"--downloader=bogus"}, strings.NewReader(a), &out, &diag))
	require.Equal(t, 2, run(t.Context(), []string{"--output-format=flac"}, strings.NewReader(a), &out, &diag))
	// Input errors are logged with zap and counted as failures.
	out.Reset()
	diag.Reset()
	require.Equal(t, 1, run(t.Context(), []string{"--offline", "https://example.com", "-"}, strings.NewReader(a), &out, &diag))
	require.Contains(t, diag.String(), "cannot resolve input entry")
	require.Contains(t, out.String(), "Mocked successfully: 1")
}

func TestLoginUsage(t *testing.T) {
	var out, diag bytes.Buffer
	require.Zero(t, run(t.Context(), []string{"login", "--help"}, nil, &out, &diag))
	require.Contains(t, diag.String(), "appledl login")
	require.Contains(t, diag.String(), "--session")
	require.Equal(t, 2, run(t.Context(), []string{"login", "extra"}, nil, &out, &diag))
	require.Contains(t, diag.String(), "unexpected argument")
	require.Equal(t, 2, run(t.Context(), []string{"login", "--bogus"}, nil, &out, &diag))
}
