package main

import "testing"

func TestEligibleUpdates(t *testing.T) {
	t.Parallel()

	makeCommit := func(msg string) pullCommit {
		var c pullCommit
		c.Commit.Message = msg
		return c
	}

	validPatch := `build: bump example

---
updated-dependencies:
- dependency-name: github.com/example/pkg
  dependency-version: 1.0.1
  update-type: version-update:semver-patch
  dependency-group: gomod
...
`
	validMajor := `build: bump major

---
updated-dependencies:
- dependency-name: github.com/example/major
  dependency-version: 2.0.0
  update-type: version-update:semver-major
  dependency-group: gomod
...
`
	duplicateTrailers := validPatch + "\n" + validPatch
	emptyName := `build: missing name

---
updated-dependencies:
- dependency-name: ""
  update-type: version-update:semver-patch
...
`

	defaultPolicy := mergePolicy{
		allowedGroups:      []string{"gomod"},
		allowedUpdateTypes: []string{"version-update:semver-minor", "version-update:semver-patch"},
	}

	tests := []struct {
		name    string
		commits []pullCommit
		policy  mergePolicy
		want    bool
	}{
		{
			name:    "empty commit slice is rejected",
			commits: []pullCommit{},
			policy:  defaultPolicy,
			want:    false,
		},
		{
			name:    "single valid commit is allowed",
			commits: []pullCommit{makeCommit(validPatch)},
			policy:  defaultPolicy,
			want:    true,
		},
		{
			name:    "multiple commits fail if any commit is disallowed",
			commits: []pullCommit{makeCommit(validPatch), makeCommit(validMajor)},
			policy:  defaultPolicy,
			want:    false,
		},
		{
			name:    "duplicate metadata trailers are rejected",
			commits: []pullCommit{makeCommit(duplicateTrailers)},
			policy:  defaultPolicy,
			want:    false,
		},
		{
			name:    "empty dependency name is rejected",
			commits: []pullCommit{makeCommit(emptyName)},
			policy:  mergePolicy{allowedUpdateTypes: []string{"version-update:semver-patch"}},
			want:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := eligibleUpdates(tt.commits, tt.policy); got != tt.want {
				t.Errorf("eligibleUpdates() = %v, want %v", got, tt.want)
			}
		})
	}
}
