// SPDX-License-Identifier: Apache-2.0

// Package manager runs a vendor's generic manager: one controller per
// generated kind, all on the same reconciler.
package manager

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/highfivelabs/krm-rest-runtime/descriptor"
	"github.com/highfivelabs/krm-rest-runtime/reconciler"
	"github.com/highfivelabs/krm-rest-runtime/rest"
)

// Options for Main.
type Options struct {
	Vendor *rest.Vendor
	Types  []byte // the vendor's embedded types.yaml
	Hooks  map[string][]reconciler.Hook
}

// Main parses flags and runs the manager until it is stopped.
//
// --groups limits the controllers to some API groups (e.g.
// "projects.gitlab.hfl.dev,groups.gitlab.hfl.dev"), so a cluster that
// installed only those groups' CRDs runs only their controllers.
//
// --endpoints is the endpoint policy (rest.Endpoints): "any" (the default)
// reaches whatever a Connection names; "public" only public https hosts,
// the vendor's own where it names them (rest.Vendor.AllowedHosts), for a
// manager many tenants share. --allowed-hosts names the only hosts a
// Connection may reach, under either. --max-response-bytes and
// --request-timeout bound each request; --api-qps and --api-burst how many
// are sent to one account (rest.Policy).
//
// --namespaces limits the manager to some namespaces: it watches and
// reconciles objects only there, so it can run with a namespaced Role, one
// manager per tenant namespace holding only that namespace's credential.
func Main(o Options) {
	var groups, metrics, probes, endpoints, allowed, namespaces string
	var leader bool
	policy := rest.DefaultPolicy
	flag.StringVar(&allowed, "allowed-hosts", "", "comma-separated hosts a Connection may reach, each a name or *.example.com (default: any the endpoint policy allows)")
	flag.Float64Var(&policy.QPS, "api-qps", 0, "requests a second to one vendor account, across all controllers (0: the vendor's own rate, else 10; negative: no limit)")
	flag.IntVar(&policy.Burst, "api-burst", 0, "requests to one vendor account at once (0: the vendor's own, else 20)")
	flag.StringVar(&groups, "groups", "", "comma-separated API groups to run controllers for (default: all)")
	flag.StringVar(&namespaces, "namespaces", "", "comma-separated namespaces to watch and reconcile (default: all)")
	flag.StringVar(&metrics, "metrics-bind-address", ":8080", "metrics address")
	flag.StringVar(&probes, "health-probe-bind-address", ":8081", "health probe address")
	flag.BoolVar(&leader, "leader-elect", true, "enable leader election")
	flag.StringVar(&endpoints, "endpoints", string(rest.EndpointsAny), "endpoint policy: any (whatever a Connection names) or public (public https hosts only, the vendor's own where it names them)")
	flag.Int64Var(&policy.MaxResponseBytes, "max-response-bytes", rest.DefaultMaxResponseBytes, "the largest API response body read")
	flag.DurationVar(&policy.RequestTimeout, "request-timeout", rest.DefaultRequestTimeout, "each API request's deadline")
	zopts := zap.Options{}
	zopts.BindFlags(flag.CommandLine)
	flag.Parse()
	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&zopts)))

	e, err := rest.ParseEndpoints(endpoints)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	policy.Endpoints = e
	if policy.AllowedHosts, err = rest.ParseAllowedHosts(allowed); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	policy.QPS, policy.Burst = Rate(o.Vendor, policy.QPS, policy.Burst)
	rest.DefaultPolicy = policy
	ctrl.Log.Info("endpoint policy", "endpoints", e, "allowedHosts", policy.AllowedHosts, "maxResponseBytes", policy.MaxResponse(), "requestTimeout", policy.Timeout().String(), "apiQPS", policy.QPS, "apiBurst", policy.Burst)

	if err := run(o, groups, metrics, probes, Namespaces(namespaces), leader); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// Rate is the request rate the manager keeps to for one account of v:
// what the flags name (qps, burst), else the vendor's own
// (rest.Vendor.RateLimit), else rest.DefaultQPS and rest.DefaultBurst. A
// negative qps is no limit (0, 0).
func Rate(v *rest.Vendor, qps float64, burst int) (float64, int) {
	if qps < 0 {
		return 0, 0
	}
	if qps == 0 && v != nil {
		qps = v.RateLimit.QPS
		if burst <= 0 {
			burst = v.RateLimit.Burst
		}
	}
	if qps <= 0 {
		qps = rest.DefaultQPS
		if burst <= 0 {
			burst = rest.DefaultBurst
		}
	}
	if burst <= 0 {
		burst = int(math.Ceil(qps))
	}
	return qps, burst
}

// Namespaces is the --namespaces list, trimmed, without empty entries or
// repeats, sorted; nil for all.
func Namespaces(list string) []string {
	seen := map[string]bool{}
	var out []string
	for _, n := range strings.Split(list, ",") {
		if n = strings.TrimSpace(n); n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

func run(o Options, groups, metrics, probes string, namespaces []string, leader bool) error {
	f, err := descriptor.Parse(o.Types)
	if err != nil {
		return fmt.Errorf("types.yaml: %w", err)
	}
	want := map[string]bool{}
	for _, g := range strings.Split(groups, ",") {
		if g = strings.TrimSpace(g); g != "" {
			want[g] = true
		}
	}
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		return err
	}
	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), managerOptions(o, scheme, metrics, probes, namespaces, leader))
	if err != nil {
		return err
	}
	run, drafts := Controllers(f, want)
	kinds := reconciler.KindsByName(f)
	for _, k := range run {
		r := &reconciler.Reconciler{Client: mgr.GetClient(), Kind: k, Vendor: o.Vendor, Connection: f.ConnectionGVK(), Hooks: o.Hooks[k.Kind], Kinds: kinds}
		if err := r.SetupWithManager(mgr); err != nil {
			return fmt.Errorf("%s: %w", k.GVK(), err)
		}
	}
	ctrl.Log.Info("controllers registered", "vendor", o.Vendor.Name, "kinds", len(run), "draftsNotRun", len(drafts), "namespaces", namespaces)
	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		return err
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		return err
	}
	return mgr.Start(ctrl.SetupSignalHandler())
}

// managerOptions are the manager's options. Secrets are never cached: the
// reconciler reads each by name, in the namespace of the object that names
// it, from the API server, so the manager neither lists nor watches
// Secrets, and needs only get (and create and update, for writeSecretRef)
// on them. With namespaces, it watches only those, and its leader election
// is its own: managers for other namespaces do not wait on it.
func managerOptions(o Options, scheme *runtime.Scheme, metrics, probes string, namespaces []string, leader bool) ctrl.Options {
	id := o.Vendor.Name + "-krm-extensions.hfl.dev"
	var c cache.Options
	if len(namespaces) > 0 {
		c.DefaultNamespaces = map[string]cache.Config{}
		for _, n := range namespaces {
			c.DefaultNamespaces[n] = cache.Config{}
		}
		sum := sha256.Sum256([]byte(strings.Join(namespaces, ",")))
		id = hex.EncodeToString(sum[:6]) + "." + id
	}
	return ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsserver.Options{BindAddress: metrics},
		HealthProbeBindAddress: probes,
		LeaderElection:         leader,
		LeaderElectionID:       id,
		Cache:                  c,
		Client:                 client.Options{Cache: &client.CacheOptions{DisableFor: []client.Object{&corev1.Secret{}}}},
	}
}

// Controllers are the kinds the manager runs a controller for: those in
// the groups wanted (all, if none is named), less the drafts, which are
// never reconciled and are named in the second list.
func Controllers(f *descriptor.File, groups map[string]bool) (run []*descriptor.Kind, drafts []string) {
	for i := range f.Kinds {
		k := &f.Kinds[i]
		if len(groups) > 0 && !groups[k.Group] {
			continue
		}
		if k.IsDraft() {
			// A draft's calls are the generator's guesses: no controller
			// runs for it, and its CRD is not in the install bundle.
			drafts = append(drafts, k.Kind+"."+k.Group)
			continue
		}
		run = append(run, k)
	}
	return run, drafts
}
