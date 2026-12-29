package bridge

import "testing"

func TestExtractArrPosterRejectsUnsafeAndLANURLs(t *testing.T) {
	cases := []struct {
		name   string
		images []arrImage
		want   string
	}{
		{
			name:   "rejects LAN URL with apikey and picks clean HTTPS remoteUrl",
			images: []arrImage{{CoverType: "poster", URL: "http://192.168.1.5:7878/MediaCover/1/poster.jpg?apikey=SECRET", RemoteURL: "https://image.tmdb.org/t/p/original/abc.jpg"}},
			want:   "https://image.tmdb.org/t/p/original/abc.jpg",
		},
		{
			name:   "rejects LAN IP even over HTTPS",
			images: []arrImage{{CoverType: "poster", RemoteURL: "https://10.20.30.40:7878/MediaCover/1/poster.jpg"}},
			want:   "",
		},
		{
			name:   "rejects embedded userinfo credentials",
			images: []arrImage{{CoverType: "poster", RemoteURL: "https://admin:secret@cdn.example.com/poster.jpg"}},
			want:   "",
		},
		{
			name:   "rejects query string secrets",
			images: []arrImage{{CoverType: "poster", RemoteURL: "https://cdn.example.com/poster.jpg?apikey=secret123"}},
			want:   "",
		},
		{
			name:   "rejects plain HTTP poster URL",
			images: []arrImage{{CoverType: "poster", RemoteURL: "http://image.tmdb.org/t/p/original/abc.jpg"}},
			want:   "",
		},
		{
			name:   "rejects control or quote characters",
			images: []arrImage{{CoverType: "poster", RemoteURL: "https://image.tmdb.org/t/p/original/a\"b.jpg"}},
			want:   "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := extractArrPoster(tc.images); got != tc.want {
				t.Fatalf("extractArrPoster() = %q, want %q", got, tc.want)
			}
		})
	}
}
