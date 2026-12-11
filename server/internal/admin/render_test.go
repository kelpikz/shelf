package admin

import "testing"

func TestAvatarURL(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"https://avatars.githubusercontent.com/u/12345?v=4", "https://avatars.githubusercontent.com/u/12345?s=56&v=4"},
		{"https://avatars.githubusercontent.com/u/12345", "https://avatars.githubusercontent.com/u/12345?s=56"},
		{"https://avatars.githubusercontent.com/u/12345?v=4&s=96", "https://avatars.githubusercontent.com/u/12345?v=4&s=96"},
		{"https://avatars.githubusercontent.com/u/12345?size=128", "https://avatars.githubusercontent.com/u/12345?size=128"},
		{"https://example.com/avatar.png", "https://example.com/avatar.png"},
		{"http://avatars.githubusercontent.com/u/12345", "http://avatars.githubusercontent.com/u/12345"},
		{"https://avatars.githubusercontent.com.evil.com/u/1", "https://avatars.githubusercontent.com.evil.com/u/1"},
		{"", ""},
	}
	for _, tt := range tests {
		if got := avatarURL(tt.in); got != tt.want {
			t.Errorf("avatarURL(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
