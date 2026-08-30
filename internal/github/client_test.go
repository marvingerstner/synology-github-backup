package github

import "testing"

func TestNextLink(t *testing.T) {
	header := `<https://api.github.com/user/repos?page=2>; rel="next", ` +
		`<https://api.github.com/user/repos?page=9>; rel="last"`
	if got := nextLink(header); got != "https://api.github.com/user/repos?page=2" {
		t.Errorf("got %q", got)
	}

	last := `<https://api.github.com/user/repos?page=1>; rel="first", ` +
		`<https://api.github.com/user/repos?page=8>; rel="prev"`
	if got := nextLink(last); got != "" {
		t.Errorf("on the last page: got %q, want an empty string", got)
	}
	if got := nextLink(""); got != "" {
		t.Errorf("empty header: got %q", got)
	}
}

func TestCloneURLEscapesTheToken(t *testing.T) {
	// A fine-grained token contains characters that must not break the URL.
	url := CloneURLWithToken("octocat/hello-world", "gh p/tok+en")
	for _, unsafe := range []string{" ", "+tok"} {
		if contains(url, unsafe) {
			t.Errorf("clone URL was not escaped: %q", url)
		}
	}
	if !contains(url, "github.com/octocat/hello-world.git") {
		t.Errorf("clone URL is missing the repository: %q", url)
	}
}

func TestErrorMessagesExplainTheStatus(t *testing.T) {
	cases := map[int]string{
		401: "token",
		403: "scope",
		404: "404",
	}
	for status, want := range cases {
		msg := (&Error{StatusCode: status}).Error()
		if !contains(msg, want) {
			t.Errorf("status %d produced %q, which does not mention %q", status, msg, want)
		}
	}
}

func contains(haystack, needle string) bool {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return true
		}
	}
	return false
}
