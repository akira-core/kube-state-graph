package build

import (
	"slices"
	"strings"

	"github.com/prometheus/common/model"

	"github.com/akira-core/kube-state-graph/pkg/promql"
)

// controllerReads decides which controller-owner and controller Application
// reads a Kubernetes-only build issues in each round, and remembers every name it has
// already asked a family for, so a name that more than one round's pods share —
// a StatefulSet owning a root pod and a co-mounter — is read once.
//
// The families split into two stages (controllerScope / deploymentScope /
// cronJobScope): the first reads what the loaded pods' owners name directly; the
// second reads the Deployments and CronJobs only the first stage's
// ReplicaSet-owner and Job-owner rows reveal.
//
// The second stage is read AHEAD of the first. The Deployment and
// CronJob controllers name what they create after themselves — a ReplicaSet
// `<deployment>-<pod-template-hash>`, a Job `<cronjob>-<scheduled-time>` — so
// the names the first stage is about to resolve can be guessed from the pods'
// owner rows, and the guess is read in the first stage's own round. Once the
// first stage returns, secondStage reads whatever it resolved that the guess did
// not cover, so a wrong or missing guess costs a round and never a row. A row the
// guess returned that no loaded pod's owner chain consults leaves the body
// unchanged: the controller indexes are read only by that chain.
type controllerReads struct {
	// source is the Application source whose controller families are read.
	source ApplicationSource
	// requested is, per family, every name a read has already been issued for.
	requested map[promql.Query]map[string]struct{}
	// directDeployments and directCronJobs are the Deployment and CronJob names
	// kube_pod_owner names directly, accumulated over every round's pods.
	directDeployments, directCronJobs []string
}

// unrequested returns the names of names no read of q has been issued for yet,
// sorted and de-duplicated, and records them as requested.
func (c *controllerReads) unrequested(q promql.Query, names []string) []string {
	if c.requested == nil {
		c.requested = map[promql.Query]map[string]struct{}{}
	}
	seen := c.requested[q]
	if seen == nil {
		seen = map[string]struct{}{}
		c.requested[q] = seen
	}
	var out []string
	for _, n := range sortedNames(names) {
		if _, ok := seen[n]; !ok {
			seen[n] = struct{}{}
			out = append(out, n)
		}
	}
	return out
}

// firstStage returns the reads of the controllers the pods' kube_pod_owner rows
// name: the ReplicaSet and Job owner families and the source's ReplicaSet, Job,
// StatefulSet and DaemonSet families; and, ahead of time, its Deployment and
// CronJob families for the names those owners imply. Each is restricted to the
// names no earlier round has read.
func (c *controllerReads) firstStage(v *topologyVectors, podOwner model.Vector) []nameRead {
	byKind := controllerScope(podOwner)
	c.directDeployments = append(c.directDeployments, byKind["Deployment"]...)
	c.directCronJobs = append(c.directCronJobs, byKind["CronJob"]...)
	applications := c.applicationReads(v, map[string][]string{
		"ReplicaSet":  byKind["ReplicaSet"],
		"Job":         byKind["Job"],
		"StatefulSet": byKind["StatefulSet"],
		"DaemonSet":   byKind["DaemonSet"],
		"Deployment":  slices.Concat(byKind["Deployment"], withoutFinalSegment(byKind["ReplicaSet"])),
		"CronJob":     slices.Concat(byKind["CronJob"], withoutFinalSegment(byKind["Job"])),
	})
	return c.nonEmpty(slices.Concat([]nameRead{
		{query: promql.QReplicaSetOwner, slot: &v.ReplicaSetOwner, scope: c.unrequested(promql.QReplicaSetOwner, byKind["ReplicaSet"])},
		{query: promql.QJobOwner, slot: &v.JobOwner, scope: c.unrequested(promql.QJobOwner, byKind["Job"])},
	}, applications))
}

// applicationReads is one read per controller family of the source whose kind
// scopes names, restricted to the names no earlier read of it covered.
func (c *controllerReads) applicationReads(v *topologyVectors, scopes map[string][]string) []nameRead {
	var out []nameRead
	for _, f := range c.source.families().controllers {
		if names, ok := scopes[f.kind]; ok {
			out = append(out, nameRead{query: f.query, slot: f.slot(v), scope: c.unrequested(f.query, names)})
		}
	}
	return out
}

// withoutFinalSegment is each name with its final `-` segment removed — the
// owner a ReplicaSet or Job name implies. A name with no segment to remove
// implies nothing, and secondStage picks its owner up once it is known.
func withoutFinalSegment(names []string) []string {
	out := make([]string, 0, len(names))
	for _, n := range names {
		if i := strings.LastIndexByte(n, '-'); i > 0 {
			out = append(out, n[:i])
		}
	}
	return out
}

// secondStage returns the reads of the Deployments and CronJobs the loaded
// ReplicaSet-owner and Job-owner rows resolve to (deploymentScope,
// cronJobScope), restricted to the names no earlier read of the family covered.
// It reads the accumulated owner vectors, so it must run after the rounds that
// landed them.
func (c *controllerReads) secondStage(v *topologyVectors) []nameRead {
	return c.nonEmpty(c.applicationReads(v, map[string][]string{
		"Deployment": deploymentScope(c.directDeployments, v.ReplicaSetOwner),
		"CronJob":    cronJobScope(c.directCronJobs, v.JobOwner),
	}))
}

// nonEmpty drops the reads with nothing to restrict on, so a round that has no
// controller work issues, and counts, nothing.
func (c *controllerReads) nonEmpty(reads []nameRead) []nameRead {
	return slices.DeleteFunc(reads, func(r nameRead) bool { return len(r.scope) == 0 })
}
