package main

import (
	"regexp"
	"slices"

	"go.yaml.in/yaml/v3"
)

var dependabotMetadata = regexp.MustCompile(`(?ms)^---\n(updated-dependencies:\n.*?)^\.\.\.$`)

type dependencyUpdate struct {
	Name  string `yaml:"dependency-name"`
	Type  string `yaml:"update-type"`
	Group string `yaml:"dependency-group"`
}

// eligibleUpdates checks the update type and group in verified commit metadata.
func eligibleUpdates(commits []pullCommit, policy mergePolicy) bool {
	if len(commits) == 0 {
		return false
	}
	for _, commit := range commits {
		trailers := dependabotMetadata.FindAllStringSubmatch(commit.Commit.Message, 2)
		if len(trailers) != 1 {
			return false
		}
		var metadata struct {
			Updates []dependencyUpdate `yaml:"updated-dependencies"`
		}
		if err := yaml.Unmarshal([]byte(trailers[0][1]), &metadata); err != nil || len(metadata.Updates) == 0 {
			return false
		}
		for _, update := range metadata.Updates {
			if update.Name == "" || !slices.Contains(policy.allowedUpdateTypes, update.Type) {
				return false
			}
			if len(policy.allowedGroups) > 0 && !slices.Contains(policy.allowedGroups, update.Group) {
				return false
			}
		}
	}
	return true
}
