package shellcheck

import "testing"

func TestCallsFlock(t *testing.T) {
	yes := []string{
		`flock /tmp/x.lock sleep 10 &`,
		`/usr/bin/flock -n /tmp/x make`,
		`FOO=1 env BAR=2 nice -n 5 flock /tmp/x go test ./...`,
		`timeout 600 flock /tmp/x true`,
		`cd x && flock /tmp/x true || echo no`,
		`echo $(flock /tmp/x date)`,
		"echo `flock /tmp/x date`",
		`bash -c 'flock /tmp/x sleep 3'`,
		`sudo -u bob flock /tmp/x true`,
		`echo "$(flock /tmp/x date)"`,
		`(flock /tmp/x true)`,
		`if true; then flock /tmp/x true; fi`,
		`2>/dev/null flock /tmp/x true`,
		`nohup setsid stdbuf -oL flock /tmp/x true`,
		`timeout -k 5 600 flock /tmp/x true`,
		"echo a\nflock /tmp/x true",
		`bash -lc "flock /tmp/x true"`,
	}
	for _, c := range yes {
		got, err := CallsFlock(c)
		if err != nil || !got {
			t.Errorf("CallsFlock(%q) = %v, %v; want true", c, got, err)
		}
	}
	no := []string{
		`echo flock`,
		`grep -rn flock internal/`,
		`cat flock.go`,
		`# flock /tmp/x`,
		`spindle run --exclusive go-heavy -- go test ./...`,
		`spindle run --step gate/unit -- sh -c 'flock /tmp/go-heavy.lock go test ./...'`,
		`git commit -m 'use flock'`,
		`command -v flock`,
		`echo ok # flock x`,
		`echo 2>&1 done`,
		``,
	}
	for _, c := range no {
		got, err := CallsFlock(c)
		if err != nil || got {
			t.Errorf("CallsFlock(%q) = %v, %v; want false", c, got, err)
		}
	}
	bad := []string{`echo 'open`, `echo $(date`, "echo `x", `echo "open`}
	for _, c := range bad {
		if _, err := CallsFlock(c); err == nil {
			t.Errorf("CallsFlock(%q): want a parse error", c)
		}
	}
}
