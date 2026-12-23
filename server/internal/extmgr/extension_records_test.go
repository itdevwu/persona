package extmgr

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
)

func TestRecordCommitRequestChecksExactCollectionGrant(t *testing.T) {
	sortKey := base64.StdEncoding.EncodeToString([]byte{1})
	data := base64.StdEncoding.EncodeToString([]byte("value"))
	params := wire.RecordsCommitParams{
		RequestID: "1733000000000:abcdefghijklmnopqrstuv", Fingerprint: strings.Repeat("0", 64),
		PartCount: 1, OpCount: 1, TotalBytes: 32, Guards: []wire.RecordGuard{},
		Ops: []wire.RecordOperation{{
			Op: "put", Collection: "archive", Key: "one", ExpectedRevision: "0",
			SortKeyB64: &sortKey, DataB64: &data,
		}},
	}
	grant := &extension.StoragePermission{Records: []string{"entries"}}
	if _, err := recordCommitRequest(params, grant); !errors.Is(err, storage.ErrDenied) {
		t.Fatalf("undeclared collection error = %v, want denied", err)
	}

	params.Ops[0].Collection = "entries"
	req, err := recordCommitRequest(params, grant)
	if err != nil || len(req.Body) == 0 {
		t.Fatalf("declared collection was rejected: %v", err)
	}
	if !recordGuardsAllowed(grant, []extension.RecordGuard{{Collection: "entries"}}) {
		t.Fatal("declared guard rejected")
	}
	if recordGuardsAllowed(grant, []extension.RecordGuard{{Collection: "archive"}}) {
		t.Fatal("undeclared high-water guard admitted")
	}
}

func TestRecordInitializationRefsAreStablePseudonyms(t *testing.T) {
	owner, installation := recordInitializationRefs("manager-a", "storage-a")
	againOwner, againInstallation := recordInitializationRefs("manager-a", "storage-a")
	if owner != againOwner || installation != againInstallation || len(owner) != 64 || len(installation) != 64 {
		t.Fatalf("refs are not stable SHA-256 pseudonyms: %q %q", owner, installation)
	}
	_, otherInstallation := recordInitializationRefs("manager-a", "storage-b")
	if installation == otherInstallation {
		t.Fatal("different storage identities share an installation ref")
	}
	otherOwner, _ := recordInitializationRefs("manager-b", "storage-a")
	if owner == otherOwner {
		t.Fatal("different managers share an owner ref")
	}
}
