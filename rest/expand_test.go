// SPDX-License-Identifier: Apache-2.0

package rest

import (
	"strings"
	"testing"
)

// A {+param} keeps its value's slashes, escaping each part; a {param}
// escapes them. A part that is empty, . or .. is refused: it would name
// another path.
func TestExpandKeepsSlashes(t *testing.T) {
	for _, c := range []struct {
		path, branch, want string
		fails              bool
	}{
		{"/git/refs/heads/{+branch}", "feature/x y", "/git/refs/heads/feature/x%20y", false},
		{"/git/refs/heads/{branch}", "feature/x", "/git/refs/heads/feature%2Fx", false},
		{"/git/refs/heads/{+branch}", "main", "/git/refs/heads/main", false},
		{"/git/refs/heads/{+branch}", "../../orgs/x", "", true},
		{"/git/refs/heads/{+branch}", "a//b", "", true},
		{"/git/refs/heads/{+branch}", "a/./b", "", true},
		{"/git/refs/heads/{+branch}", "", "", true},
		{"/repos/{branch}/hooks", ".", "", true},
		{"/repos/{branch}/hooks", "..", "", true},
		{"/repos/{branch}/hooks", "...", "/repos/.../hooks", false},
		{"/repos/{branch}/hooks", "../x", "/repos/..%2Fx/hooks", false},
		{"/repos/{branch}/hooks", ".x", "/repos/.x/hooks", false},
	} {
		got, err := Expand(c.path, map[string]string{"branch": c.branch})
		if (err != nil) != c.fails || got != c.want {
			t.Errorf("Expand(%s, %q) = %q, %v; want %q, fails %v", c.path, c.branch, got, err, c.want, c.fails)
		}
	}
}

// A path that begins "/../" leaves the base URL's version (Client.url), so
// only a descriptor's own path may begin that way: no value can make one.
func TestExpandValueCannotLeaveTheBaseURL(t *testing.T) {
	values := []string{"..", "../x", "/..", "/../x", "x/../..", "%2e%2e", "%2e%2e/x", `..\x`}
	for _, path := range []string{"/{v}", "/{+v}", "{v}", "{+v}", "/{v}/x", "/{+v}/x"} {
		for _, v := range values {
			got, err := Expand(path, map[string]string{"v": v})
			if err == nil && (got == "/.." || strings.HasPrefix(got, "/../")) {
				t.Errorf("Expand(%s, %q) = %q: it would drop the base URL's version", path, v, got)
			}
		}
	}
}
