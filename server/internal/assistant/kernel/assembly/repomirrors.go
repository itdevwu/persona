package assembly

import (
	"context"
	"net/http"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/repomirrors"
	"github.com/nwverse/persona/server/internal/repositorywire"
)

// RepoMirrorsPorts are the repository catalog questions mirroring asks. The exported alias names an unexported
// constructor record, keeping the composition API explicit without adding an exported-field record to the domain
// ratchet.
type RepoMirrorsPorts = repoMirrorsPorts

type repoMirrorsPorts struct {
	ManagerIdentity      func() string
	MirrorSource         func(ctx context.Context, id string) (repositorywire.Identity, string, error)
	WriteRepositoryError func(w http.ResponseWriter, err error)
}

// NewRepoMirrors constructs repository mirroring on the root's narrow ports.
func NewRepoMirrors(base platform.Base, p RepoMirrorsPorts) *repomirrors.Component {
	return repomirrors.New(repoMirrorsHost{Base: base, repoMirrorsPorts: p})
}

type repoMirrorsHost struct {
	platform.Base
	repoMirrorsPorts
}

func (h repoMirrorsHost) ManagerIdentity() string { return h.repoMirrorsPorts.ManagerIdentity() }

func (h repoMirrorsHost) MirrorSource(ctx context.Context, id string) (repositorywire.Identity, string, error) {
	return h.repoMirrorsPorts.MirrorSource(ctx, id)
}

func (h repoMirrorsHost) WriteRepositoryError(w http.ResponseWriter, err error) {
	h.repoMirrorsPorts.WriteRepositoryError(w, err)
}
