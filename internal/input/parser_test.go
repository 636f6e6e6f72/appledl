package input

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFiles(t *testing.T) {
	const u = "https://music.apple.com/us/song/1"
	for name, data := range map[string]string{
		"list.txt":   "# hi\n" + u + "\r\n",
		"list.csv":   "name,url\n\"a,b\"," + u,
		"list.json":  `{"songs":[{"url":"` + u + `"}]}`,
		"list.jsonl": `"` + u + `"`,
		"list.m3u8":  "\ufeff#EXTM3U\n#EXTINF:2,Name\n" + u,
		"list.m3u":   "#EXTM3U\n" + u,
		"-":          `["` + u + `"]`,
	} {
		songs, e := Read(name, strings.NewReader(data))
		require.NoError(t, e, name)
		require.Len(t, songs, 1)
		require.Equal(t, u, songs[0].URL)
	}
	for _, v := range []string{"", "{}", "{", "[]", "<xml>", "null\n{}"} {
		_, err := Read("list.json", strings.NewReader(v))
		require.Error(t, err)
	}
}

func TestXML(t *testing.T) {
	const xml = `<?xml version="1.0"?><plist version="1.0"><dict><key>Tracks</key><dict>
 <key>1</key><dict><key>Store ID</key><integer>111</integer><key>Name</key><string>One</string></dict>
 <key>2</key><dict><key>Store ID</key><integer>222</integer><key>Name</key><string>Two</string></dict>
 </dict><key>Playlists</key><array><dict><key>Playlist Items</key><array>
 <dict><key>Track ID</key><integer>2</integer></dict>
 <dict><key>Track ID</key><integer>1</integer></dict>
 </array></dict></array></dict></plist>`
	songs, e := Read("x.xml", strings.NewReader(xml))
	require.NoError(t, e)
	require.Len(t, songs, 2)
	require.Equal(t, "Two", songs[0].Title)
	require.Equal(t, "https://music.apple.com/us/song/111", songs[1].URL)
}
