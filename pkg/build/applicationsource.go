package build

import "fmt"

// ApplicationSource chooses what a pod's ArgoCD Application is read from. The
// zero value means label.
type ApplicationSource string

const (
	// ApplicationSourceLabel reads a controller's app.kubernetes.io/instance
	// label and falls back to its tracking-id annotation.
	ApplicationSourceLabel ApplicationSource = "label"
	// ApplicationSourceAnnotation reads the annotation alone and issues no
	// label query, for estates where the label holds something else, such as
	// a Helm release name.
	ApplicationSourceAnnotation ApplicationSource = "annotation"
)

// Valid reports whether s is a source this package reads.
func (s ApplicationSource) Valid() bool {
	switch s {
	case "", ApplicationSourceLabel, ApplicationSourceAnnotation:
		return true
	default:
		return false
	}
}

// readsLabels reports whether the controller-label families are read.
func (s ApplicationSource) readsLabels() bool { return s != ApplicationSourceAnnotation }

// validate rejects an unknown source. build.New cannot return an error, so
// every build and lookup calls this before its first query.
func (s ApplicationSource) validate() error {
	if s.Valid() {
		return nil
	}
	return fmt.Errorf("unknown application source %q: must be %q or %q",
		string(s), ApplicationSourceLabel, ApplicationSourceAnnotation)
}
