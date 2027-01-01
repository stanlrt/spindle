package preview

import "testing"

func mapLookup(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestDetectMode(t *testing.T) {
	cases := []struct {
		name string
		goos string
		env  map[string]string
		want Mode
	}{
		{
			name: "macos desktop",
			goos: "darwin",
			env:  nil,
			want: ModeLocal,
		},
		{
			name: "windows desktop",
			goos: "windows",
			env:  nil,
			want: ModeLocal,
		},
		{
			name: "linux with x11 display",
			goos: "linux",
			env:  map[string]string{"DISPLAY": ":0"},
			want: ModeLocal,
		},
		{
			name: "linux with wayland display",
			goos: "linux",
			env:  map[string]string{"WAYLAND_DISPLAY": "wayland-0"},
			want: ModeLocal,
		},
		{
			name: "headless linux without display",
			goos: "linux",
			env:  map[string]string{},
			want: ModeRemote,
		},
		{
			name: "headless linux with whitespace display",
			goos: "linux",
			env:  map[string]string{"DISPLAY": "   "},
			want: ModeRemote,
		},
		{
			name: "ssh connection on macos",
			goos: "darwin",
			env:  map[string]string{"SSH_CONNECTION": "10.0.0.1 12345 10.0.0.2 22"},
			want: ModeRemote,
		},
		{
			name: "ssh client on linux with display",
			goos: "linux",
			env:  map[string]string{"DISPLAY": ":0", "SSH_CLIENT": "10.0.0.1 12345 22"},
			want: ModeRemote,
		},
		{
			name: "ssh tty set",
			goos: "darwin",
			env:  map[string]string{"SSH_TTY": "/dev/pts/0"},
			want: ModeRemote,
		},
		{
			name: "remote containers marker",
			goos: "darwin",
			env:  map[string]string{"REMOTE_CONTAINERS": "true"},
			want: ModeRemote,
		},
		{
			name: "codespaces marker",
			goos: "linux",
			env:  map[string]string{"DISPLAY": ":0", "CODESPACES": "true"},
			want: ModeRemote,
		},
		{
			name: "kubernetes marker",
			goos: "linux",
			env:  map[string]string{"DISPLAY": ":0", "KUBERNETES_SERVICE_HOST": "10.96.0.1"},
			want: ModeRemote,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DetectMode(tc.goos, mapLookup(tc.env)); got != tc.want {
				t.Errorf("DetectMode(%q, %v) = %q, want %q", tc.goos, tc.env, got, tc.want)
			}
		})
	}
}

func TestResolveMode(t *testing.T) {
	sshEnv := mapLookup(map[string]string{"SSH_CONNECTION": "1 2 3 4"})
	desktopEnv := mapLookup(nil)

	if got, err := ResolveMode(true, false, "linux", sshEnv); err != nil || got != ModeLocal {
		t.Fatalf("force local: got (%q, %v), want (%q, nil)", got, err, ModeLocal)
	}
	if got, err := ResolveMode(false, true, "darwin", desktopEnv); err != nil || got != ModeRemote {
		t.Fatalf("force remote: got (%q, %v), want (%q, nil)", got, err, ModeRemote)
	}
	if _, err := ResolveMode(true, true, "darwin", desktopEnv); err == nil {
		t.Fatal("expected error when both --local and --remote are specified")
	}
	if got, err := ResolveMode(false, false, "darwin", desktopEnv); err != nil || got != ModeLocal {
		t.Fatalf("auto desktop: got (%q, %v), want (%q, nil)", got, err, ModeLocal)
	}
	if got, err := ResolveMode(false, false, "linux", sshEnv); err != nil || got != ModeRemote {
		t.Fatalf("auto ssh: got (%q, %v), want (%q, nil)", got, err, ModeRemote)
	}
}

func TestSSHForwardCommand(t *testing.T) {
	for _, tc := range []struct {
		host string
		want string
	}{
		{"example-host", "ssh -L 43210:127.0.0.1:43210 example-host"},
		{"build.box_01.local", "ssh -L 43210:127.0.0.1:43210 build.box_01.local"},
		{"", "ssh -L 43210:127.0.0.1:43210 <host>"},
		{"-oProxyCommand=id", "ssh -L 43210:127.0.0.1:43210 <host>"},
		{"host;rm -rf /", "ssh -L 43210:127.0.0.1:43210 <host>"},
		{"bad host", "ssh -L 43210:127.0.0.1:43210 <host>"},
		{"host$(id)", "ssh -L 43210:127.0.0.1:43210 <host>"},
		{".leading-dot", "ssh -L 43210:127.0.0.1:43210 <host>"},
	} {
		if got := SSHForwardCommand(43210, tc.host); got != tc.want {
			t.Errorf("SSHForwardCommand(43210, %q) = %q, want %q", tc.host, got, tc.want)
		}
	}
}

func TestOpenBrowserValidation(t *testing.T) {
	for _, bad := range []string{
		"",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"ftp://127.0.0.1:8080/index.html",
		"http:///no-host.html",
		"http://127.0.0.1:8080/has space.html",
		"http://127.0.0.1:8080/has\nnewline",
		"https://example.com/\tbad",
	} {
		if err := OpenBrowser("linux", bad); err == nil {
			t.Errorf("OpenBrowser(%q) unexpectedly succeeded", bad)
		}
	}
	for _, good := range []string{
		"http://127.0.0.1:8080/index.html",
		"https://demo.trycloudflare.com/my%20page%20%231.html",
	} {
		if err := validateBrowserURL(good); err != nil {
			t.Errorf("validateBrowserURL(%q) = %v, want nil", good, err)
		}
	}
}
