package land

import (
	"strings"
	"testing"
)

func TestCompose(t *testing.T) {
	// step publishes a candidate over what is there.
	step := func(pr PullRequest, title, body string) PullRequest {
		pr.Title, pr.Body = compose(pr, title, body)
		pr.URL = "u"
		return pr
	}
	first := step(PullRequest{}, "One", "Report 1\n")
	for _, tc := range []struct {
		name  string
		edit  func(*PullRequest)
		title string
		has   []string
	}{
		{"untouched", func(*PullRequest) {}, "Two", nil},
		{"title by a person", func(pr *PullRequest) { pr.Title = "Mine" }, "Mine", nil},
		{"text around ours", func(pr *PullRequest) { pr.Body = "Above\r\n" + strings.ReplaceAll(pr.Body, "\n", "\r\n") + "\r\nBelow" }, "Two", []string{"Above\n", "\nBelow"}},
		{"all text by a person", func(pr *PullRequest) { pr.Body = "Mine" }, "One", []string{"Mine\n\n"}},
		{"all on one line", func(pr *PullRequest) { pr.Body = strings.ReplaceAll(pr.Body, "\n", " ") + " Below" }, "Two", []string{" Below"}},
		{"end mark gone", func(pr *PullRequest) { pr.Body = strings.ReplaceAll(pr.Body, endMark, "Mine") }, "One", []string{"Report 1\nMine\n\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := first
			tc.edit(&pr)
			owned := strings.Contains(pr.Body, endMark)
			// The second candidate, that one again, and a third.
			second := step(pr, "Two", "Report 2 quotes "+endMark)
			if again := step(second, "Two", "Report 2 quotes "+endMark); again != second {
				t.Errorf("again = %+v, want %+v", again, second)
			}
			if second.Title != tc.title || !strings.Contains(second.Body, "Report 2") || owned && strings.Contains(second.Body, "Report 1") {
				t.Errorf("second = %+v, want the title %q and the new report", second, tc.title)
			}
			third := step(second, "Three", "Report 3")
			if strings.Contains(third.Body, "Report 2") || strings.Count(third.Body, endMark) != 1 {
				t.Errorf("third = %+v, want only the new report", third)
			}
			for _, want := range tc.has {
				if !strings.Contains(third.Body, want) {
					t.Errorf("third = %+v, want it to keep %q", third, want)
				}
			}
		})
	}
}

func TestComposeCuts(t *testing.T) {
	title, body := compose(PullRequest{}, strings.Repeat("ü", 300), strings.Repeat("é", 70000))
	if title != strings.Repeat("ü", 253)+"..." {
		t.Errorf("title = %q, want 256 characters", title)
	}
	if n := len([]rune(body)); n != maxBody || !strings.HasSuffix(body, "has the whole text)\n"+endMark) {
		t.Errorf("body has %d characters, want %d with a note and the end mark", n, maxBody)
	}
	// A person took all the room.
	for _, free := range []int{0, 10, 200, 300} {
		pr := PullRequest{URL: "u", Title: "Mine", Body: strings.Repeat("x\r\n", 10) + strings.Repeat("x", maxBody-30-free)}
		title, body := compose(pr, "T", strings.Repeat("Report", 100))
		if n := len([]rune(body)); n > maxBody {
			t.Errorf("%d free: body has %d characters, want at most %d", free, n, maxBody)
		}
		if marked := strings.HasSuffix(body, endMark); marked != (free >= 200) || !marked && (title != pr.Title || body != pr.Body) {
			t.Errorf("%d free: marks: %v, title %q; want the old text or both marks", free, marked, title)
		}
	}
}
