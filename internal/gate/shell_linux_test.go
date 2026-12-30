package gate

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// Each line starts a process that leaves the process group of the command. The
// last one leaves the session too.
var leaving = map[string]string{
	"timeout": `timeout 600 sh -c 'trap "" TERM; echo $$ > child; while :; do sleep 1; done'`,
	"setsid":  `setsid sh -c 'trap "" TERM; echo $$ > child; while :; do sleep 1; done'`,
}

func TestShellEndsWhatLeftItsGroup(t *testing.T) {
	const started = "; until test -s child; do sleep 0.01; done"
	for name, line := range leaving {
		t.Run(name+" at the limit", func(t *testing.T) {
			exit, dir, err := shell(t, context.Background(), line+"; echo done", 2*time.Second)
			if err != nil || !exit.TimedOut {
				t.Errorf("exit = %+v, %v; want a time out", exit, err)
			}
			wantGone(t, filepath.Join(dir, "child"))
		})
		t.Run(name+" after the command", func(t *testing.T) {
			exit, dir, err := shell(t, context.Background(), line+" & true"+started, time.Minute)
			if err != nil || exit != (Exit{}) {
				t.Errorf("exit = %+v, %v; want success", exit, err)
			}
			wantGone(t, filepath.Join(dir, "child"))
		})
	}
}

// A command that ends must not take the processes of another one with it.
func TestShellLeavesOtherCommandsAlone(t *testing.T) {
	other := make(chan Exit, 1)
	dir := t.TempDir()
	go func() {
		exit, _ := Shell{}.Run(context.Background(), Command{Line: "touch started; setsid sh -c 'until test -e ../end; do sleep 0.01; done; exit 3'; exit $?", Dir: dir, Limit: time.Minute, Log: filepath.Join(dir, "log")})
		other <- exit
	}()
	exit, _, err := shell(t, context.Background(), "until test -e '"+dir+"/started'; do sleep 0.01; done; setsid sleep 600 &", time.Minute)
	if err != nil || exit != (Exit{}) {
		t.Errorf("exit = %+v, %v; want success", exit, err)
	}
	write(t, filepath.Join(filepath.Dir(dir), "end"), "")
	if got := <-other; got != (Exit{Code: 3}) {
		t.Errorf("exit of the other command = %+v, want code 3", got)
	}
}
