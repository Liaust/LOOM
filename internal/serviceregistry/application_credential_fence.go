package serviceregistry

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func (b ApplicationOpenBaoBinding) credentialDigest() string {
	scopes := slices.Clone(b.Scopes)
	slices.Sort(scopes)
	return applicationSHA(struct {
		Kind                                    string
		Owner                                   ApplicationOwner
		Ref, Destination, Source, GrantRevision string
		Mount, Path, Field, Account             string
		Scopes                                  []string
		Version                                 int64
	}{
		"openbao-credential-v1", b.Owner, b.credentialRef, b.credentialPath, b.Source, b.GrantRevision,
		b.Mount, b.Path, b.Field, b.Account, scopes, b.Version,
	})
}

func (p ApplicationHostPolicy) validateApplicationCredentialFence(grant ApplicationGrant) error {
	fenced := false
	for ref, value := range grant.Credentials {
		if value.OpenBaoBinding != "" {
			if fenced || !applicationDigestPattern.MatchString(value.OpenBaoBinding) || strings.HasPrefix(value.Path, "/nix/store/") {
				return applicationError("credential.policy_invalid")
			}
			fenced = true
			if policy := p.Provisioning; policy != nil {
				if applicationCredentialUnderRoot(value.Path, policy.RuntimeCredentialRoot) ||
					(policy.Proton != nil && applicationCredentialUnderRoot(value.Path, policy.Proton.CredentialRoot)) {
					return applicationError("credential.policy_invalid")
				}
			}
		}
		for _, other := range p.Grants {
			for otherRef, otherValue := range other.Credentials {
				if otherValue.Path == value.Path && (other.Owner != grant.Owner || otherRef != ref) &&
					(value.OpenBaoBinding != "" || otherValue.OpenBaoBinding != "") {
					return applicationError("credential.policy_invalid")
				}
			}
		}
	}
	return nil
}

func applicationCredentialUnderRoot(path, root string) bool {
	return root != "" && (path == root || strings.HasPrefix(path, root+"/"))
}

// The private store records custody of the inode published by the helper. It
// holds no credential bytes, value digest, token, account, or source path.
type applicationCredentialFenceProof struct {
	Binding    string
	Filesystem string
	File       applicationRuntimeCredentialFileIdentity
	DeletesAt  time.Time
}

func applicationCredentialFenceFile(path string, uid uint32) (applicationCredentialFenceProof, error) {
	st, err := applicationPrerequisiteStat(path, uid)
	if errors.Is(err, os.ErrNotExist) {
		return applicationCredentialFenceProof{}, os.ErrNotExist
	}
	if err != nil || st.Uid != uid || st.Mode != unix.S_IFREG|0600 || st.Nlink != 1 || st.Size <= 0 || st.Size > applicationOpenBaoMaxValue {
		return applicationCredentialFenceProof{}, applicationError("credential.custody")
	}
	var fs unix.Statfs_t
	err = unix.Statfs(path, &fs)
	after, statErr := applicationPrerequisiteStat(path, uid)
	file := applicationRuntimeCredentialIdentity(st)
	if err != nil || statErr != nil || fs.Fsid == (unix.Statfs_t{}).Fsid || applicationRuntimeCredentialIdentity(after) != file {
		return applicationCredentialFenceProof{}, applicationError("credential.custody")
	}
	return applicationCredentialFenceProof{File: file, Filesystem: applicationFilesystemKey(fs)}, nil
}

// Call under the application owner lock. Only an authorized apply can create
// material. Inspection and admission never resolve a value or repair a file.
func (r ApplicationRuntime) checkApplicationCredentialFence(ctx context.Context, grant ApplicationGrant, policyDigest string, materialize bool) error {
	for ref, policy := range grant.Credentials {
		if policy.OpenBaoBinding == "" {
			// A later unmarked policy cannot load a previously fenced path.
			proofPath := filepath.Join(r.Store.Root, applicationCredentialFenceKey(policy.Path)+".json")
			if _, err := os.Lstat(proofPath); !errors.Is(err, os.ErrNotExist) {
				return applicationError("credential.revision_conflict")
			}
			continue
		}
		if err := r.checkOpenBaoCredential(ctx, grant, ref, policyDigest, policy, materialize); err != nil {
			return err
		}
	}
	return nil
}

func applicationCredentialFenceKey(path string) string {
	return "openbao-proof-" + applicationSHA(path)[7:]
}

func (r ApplicationRuntime) checkOpenBaoCredential(ctx context.Context, grant ApplicationGrant, ref, policyDigest string, policy ApplicationCredentialPolicy, materialize bool) error {
	resolver, ok := r.Credentials.(*applicationOpenBaoResolver)
	if !ok || resolver == nil || resolver.lease == nil {
		return applicationError("credential.resolver_unavailable")
	}
	b := resolver.binding
	if b.Owner != grant.Owner || b.credentialRef != ref || b.credentialPath != policy.Path ||
		b.GrantRevision != policy.Revision || b.credentialDigest() != policy.OpenBaoBinding {
		return applicationError("credential.revision_conflict")
	}
	ctx, cancel := context.WithTimeout(ctx, applicationOpenBaoTimeout)
	defer cancel()
	authorize := func(deletesAt time.Time) error {
		p, err := r.policy()
		if err != nil || applicationSHA(p) != policyDigest {
			return applicationError("credential.revision_conflict")
		}
		current, err := p.grant(grant.Owner)
		if err != nil || applicationSHA(current) != applicationSHA(grant) {
			return applicationError("credential.revision_conflict")
		}
		if _, err := resolver.currentLease(ctx); err != nil {
			return applicationCredentialResolutionError(err)
		}
		if !deletesAt.IsZero() && !time.Now().Before(deletesAt) {
			return applicationError("credential.value_invalid")
		}
		return nil
	}
	key := applicationCredentialFenceKey(policy.Path)
	var proof applicationCredentialFenceProof
	_, proofErr := applicationPrerequisiteRead(filepath.Join(r.Store.Root, key+".json"), r.Store.OwnerUID, false, &proof)
	live, fileErr := applicationCredentialFenceFile(policy.Path, r.Store.OwnerUID)
	if fileErr == nil {
		if proofErr != nil || proof.Binding != policy.OpenBaoBinding || proof.Filesystem != live.Filesystem {
			return applicationError("credential.recovery_required")
		}
		if proof.File.Device != live.File.Device {
			id := ApplicationCredentialIdentity{Filesystem: live.Filesystem, Device: live.File.Device}
			if !id.verifiesRenumbering(policy.Path) {
				return applicationError("credential.recovery_required")
			}
			proof.File.Device = live.File.Device
		}
		if proof.File != live.File {
			return applicationError("credential.recovery_required")
		}
		return authorize(proof.DeletesAt)
	}
	if !errors.Is(fileErr, os.ErrNotExist) {
		return fileErr
	}
	if !materialize || !errors.Is(proofErr, os.ErrNotExist) {
		return applicationError("credential.recovery_required")
	}
	var installed ApplicationInstallation
	if err := r.Store.read("installation-"+grant.Owner.Instance(), &installed); err == nil {
		if installed.Request != nil && installed.Request.CredentialRevisions[ref] != "" {
			return applicationError("credential.recovery_required")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return applicationError("credential.recovery_required")
	}
	if err := authorize(time.Time{}); err != nil {
		return err
	}
	value, deletesAt, err := resolver.resolve(ctx, b.Owner, b.Source)
	defer clear(value)
	if err != nil {
		return applicationCredentialResolutionError(err)
	}
	if err = applicationPublishCredentialChecked(ctx, policy.Path, value, r.Store.OwnerUID, func() error {
		return authorize(deletesAt)
	}); err != nil {
		return err
	}
	proof, err = applicationCredentialFenceFile(policy.Path, r.Store.OwnerUID)
	if err != nil {
		return applicationError("credential.custody")
	}
	proof.Binding, proof.DeletesAt = policy.OpenBaoBinding, deletesAt
	// A crash or write failure after publication leaves an unproved file.
	// Retries hold it for recovery instead of adopting or overwriting it.
	if err = r.Store.write(key, proof); err != nil {
		return applicationError("credential.recovery_required")
	}
	return nil
}
