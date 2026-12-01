// Copyright 2026 High Five Labs
// SPDX-License-Identifier: Apache-2.0

package kindtest

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"sigs.k8s.io/yaml"
)

// SecretVerbs are the only verbs a manager's ClusterRole may grant on
// Secrets: get, as it reads each by name (a Connection's secretRef, a
// spec's secretRefs), and create and update where a kind writes the
// Secret an object's writeSecretRef names. It never lists or watches them
// (manager.Main does not cache Secrets).
var SecretVerbs = []string{"create", "get", "update"}

// ValidDeployConfig checks a vendor repository's install manifests in dir
// (the repository root): config/rbac/rbac.yaml grants get on Secrets and
// nothing beyond SecretVerbs, and config/manager/manager.yaml's manager container has a
// memory limit and GOMEMLIMIT set from it.
func ValidDeployConfig(t *testing.T, dir string) {
	t.Helper()
	problems, err := DeployConfigProblems(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error(p)
	}
}

// DeployConfigProblems is ValidDeployConfig's findings.
func DeployConfigProblems(dir string) ([]string, error) {
	var problems []string
	rbac, err := os.ReadFile(filepath.Join(dir, "config", "rbac", "rbac.yaml"))
	if err != nil {
		return nil, err
	}
	roles := 0
	for _, doc := range documents(rbac) {
		var role rbacv1.ClusterRole
		if err := yaml.Unmarshal(doc, &role); err != nil || role.Kind != "ClusterRole" {
			continue
		}
		roles++
		granted := false
		for _, rule := range role.Rules {
			if !slices.Contains(rule.APIGroups, "") || !slices.Contains(rule.Resources, "secrets") && !slices.Contains(rule.Resources, "*") {
				continue
			}
			granted = true
			var extra []string
			for _, verb := range rule.Verbs {
				if !slices.Contains(SecretVerbs, verb) {
					extra = append(extra, verb)
				}
			}
			if len(extra) > 0 || !slices.Contains(rule.Verbs, "get") {
				problems = append(problems, fmt.Sprintf("rbac.yaml: ClusterRole %s grants %v on secrets; want get, and nothing beyond %v (Secrets are read by name, never listed or watched)", role.Name, rule.Verbs, SecretVerbs))
			}
		}
		if !granted {
			problems = append(problems, fmt.Sprintf("rbac.yaml: ClusterRole %s grants nothing on secrets; want %v", role.Name, SecretVerbs))
		}
	}
	if roles == 0 {
		problems = append(problems, "rbac.yaml: no ClusterRole")
	}

	mgr, err := os.ReadFile(filepath.Join(dir, "config", "manager", "manager.yaml"))
	if err != nil {
		return nil, err
	}
	found := false
	for _, doc := range documents(mgr) {
		var d appsv1.Deployment
		if err := yaml.Unmarshal(doc, &d); err != nil || d.Kind != "Deployment" {
			continue
		}
		for _, c := range d.Spec.Template.Spec.Containers {
			if c.Name != "manager" {
				continue
			}
			found = true
			if _, ok := c.Resources.Limits["memory"]; !ok {
				problems = append(problems, "manager.yaml: the manager container has no memory limit")
			}
			set := false
			for _, e := range c.Env {
				if e.Name != "GOMEMLIMIT" {
					continue
				}
				set = true
				if e.ValueFrom == nil || e.ValueFrom.ResourceFieldRef == nil || e.ValueFrom.ResourceFieldRef.Resource != "limits.memory" {
					problems = append(problems, "manager.yaml: GOMEMLIMIT is not set from the container's limits.memory")
				} else if div := e.ValueFrom.ResourceFieldRef.Divisor; !div.IsZero() && div.Value() != 1 {
					problems = append(problems, "manager.yaml: GOMEMLIMIT's divisor must be 1 (GOMEMLIMIT is in bytes)")
				}
			}
			if !set {
				problems = append(problems, "manager.yaml: the manager container sets no GOMEMLIMIT")
			}
		}
	}
	if !found {
		problems = append(problems, "manager.yaml: no Deployment with a manager container")
	}
	return problems, nil
}

func documents(b []byte) [][]byte {
	var out [][]byte
	for _, d := range bytes.Split(b, []byte("\n---")) {
		if strings.TrimSpace(string(d)) != "" {
			out = append(out, d)
		}
	}
	return out
}
