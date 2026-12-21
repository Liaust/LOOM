package serviceregistry

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/sys/unix"
	"loom.local/loom/internal/boxregistry"
	pc "loom.local/loom/internal/projectcontracts"
)

// NativeApplicationBrowseBinding comes from trusted host assembly for one
// existing view. Data and ViewInode pin previously verified custody, including
// when the mount is missing or the directory is replaced before daemon start.
type NativeApplicationBrowseBinding struct {
	Owner       ApplicationOwner         `json:"owner"`
	BoxID       string                   `json:"box_id,omitempty"`
	ProjectName string                   `json:"project_name"`
	DataKey     string                   `json:"data_key"`
	View        pc.ApplicationDataBrowse `json:"view"`
	Data        ApplicationDataIdentity  `json:"data"`
	ViewInode   uint64                   `json:"view_inode"`
}

type NativeApplicationBrowse struct {
	bindings map[string]NativeApplicationBrowseBinding
	refs     []string
	boxes    map[string]string
}

// The host supplies the approved views from this node's protected pool.
// The Files service still checks current project and Box access on every read.
func DecodeNativeApplicationBrowse(raw []byte, node, pool string) (*NativeApplicationBrowse, error) {
	var views []NativeApplicationBrowseBinding
	if err := applicationDecodeJSON(raw, &views); err != nil {
		return nil, err
	}
	if views == nil {
		return nil, applicationError("browse.binding_invalid")
	}
	for _, v := range views {
		if v.Owner.NodeID != node || v.Data.Mount != pool || v.Data.Path == pool {
			return nil, applicationError("browse.binding_invalid")
		}
	}
	return NewNativeApplicationBrowse(views)
}

// NewNativeApplicationBrowse takes an explicit set of existing views. It
// validates trusted inputs without opening directories or adopting whatever
// happens to be mounted when loomd starts.
func NewNativeApplicationBrowse(bindings []NativeApplicationBrowseBinding) (*NativeApplicationBrowse, error) {
	reader := &NativeApplicationBrowse{bindings: make(map[string]NativeApplicationBrowseBinding, len(bindings)), boxes: make(map[string]string)}
	for _, binding := range bindings {
		id := binding.Data
		if !binding.Owner.valid() || !applicationKeyPattern.MatchString(binding.DataKey) ||
			binding.BoxID != "" && !boxregistry.IsBoxRef("box:"+binding.BoxID) ||
			len(binding.ProjectName) > 160 || strings.ContainsAny(binding.ProjectName, "\x00\r\n") ||
			!binding.View.Valid() || binding.ViewInode == 0 || id.Filesystem == "" || id.PoolInode == 0 || id.Inode == 0 ||
			!applicationAbsolutePath(id.Mount) || !applicationAbsolutePath(id.Path) ||
			(id.Path != id.Mount && !strings.HasPrefix(id.Path, id.Mount+string(filepath.Separator))) ||
			(binding.View.Subpath == "" && binding.ViewInode != id.Inode) {
			return nil, applicationError("browse.binding_invalid")
		}
		// All views sharing an old identity must agree on its Box. A bound
		// native view cannot confer access to a second, legacy view by ID.
		project := binding.Owner.ProjectID
		if previous, ok := reader.boxes[project]; ok && previous != binding.BoxID {
			return nil, applicationError("browse.binding_invalid")
		}
		reader.boxes[project] = binding.BoxID
		ref := applicationBrowseRootRef(binding.Owner, binding.DataKey)
		if _, exists := reader.bindings[ref]; exists {
			return nil, applicationError("browse.binding_invalid")
		}
		// Device and mount ID can change across namespaces or reboot. The
		// durable identity and view determine the revision seen by clients.
		binding.Data.Device = 0
		binding.Data.MountID = 0
		reader.bindings[ref] = binding
		reader.refs = append(reader.refs, ref)
	}
	sort.Strings(reader.refs)
	return reader, nil
}

// BrowseBoxBindings returns the host-supplied grants for existing views.
// The old identity is retained so deep links, archives and client caches
// continue to refer to the same view. An empty value needs legacy resolution.
func (r *NativeApplicationBrowse) BrowseBoxBindings() map[string]string {
	out := make(map[string]string, len(r.boxes))
	for id, box := range r.boxes {
		out[id] = box
	}
	return out
}

func (r *NativeApplicationBrowse) ReadBrowse(ctx context.Context, q ApplicationBrowseRead) (ApplicationBrowseResult, error) {
	if q.Operation == "open" {
		return ApplicationBrowseResult{}, applicationError("browse.descriptor_exchange_required")
	}
	out, _, err := r.read(ctx, q)
	return out, err
}

func (r *NativeApplicationBrowse) OpenBrowse(ctx context.Context, q ApplicationBrowseRead) (*os.File, ApplicationBrowseRoot, error) {
	q.Operation = "open"
	out, file, err := r.read(ctx, q)
	if err != nil {
		return nil, ApplicationBrowseRoot{}, err
	}
	return file, *out.Root, nil
}

func (r *NativeApplicationBrowse) read(ctx context.Context, q ApplicationBrowseRead) (ApplicationBrowseResult, *os.File, error) {
	if err := ctx.Err(); err != nil {
		return ApplicationBrowseResult{}, nil, err
	}
	if err := q.validateProjectSelection(); err != nil {
		return ApplicationBrowseResult{}, nil, err
	}
	if q.Operation == "catalog" {
		out, err := r.catalog(ctx, q)
		return out, nil, err
	}
	if err := q.validateSelectedRef(); err != nil {
		return ApplicationBrowseResult{}, nil, err
	}
	binding, exists := r.bindings[q.Ref]
	if !exists {
		return ApplicationBrowseResult{}, nil, applicationError("browse.private")
	}
	root, anchor, mountID, err := binding.openRoot(q.Ref)
	if err != nil {
		return ApplicationBrowseResult{}, nil, err
	}
	defer anchor.Close()
	return applicationBrowseReadAt(ctx, q, root, anchor, &mountID)
}

func (r *NativeApplicationBrowse) catalog(ctx context.Context, q ApplicationBrowseRead) (ApplicationBrowseResult, error) {
	out := ApplicationBrowseResult{Roots: []ApplicationBrowseRoot{}}
	if err := q.setPageLimit(); err != nil {
		return out, err
	}
	index := 0
	for _, ref := range r.refs {
		if err := ctx.Err(); err != nil {
			return ApplicationBrowseResult{}, err
		}
		binding := r.bindings[ref]
		if !q.permitsProject(binding.Owner.ProjectID) {
			continue
		}
		if index >= q.Cursor {
			if len(out.Roots) == q.Limit {
				out.NextCursor = index
				break
			}
			root, file, _, err := binding.openRoot(ref)
			if err != nil {
				root.Reason = applicationSafeError(err)
			} else {
				file.Close()
			}
			out.Roots = append(out.Roots, root)
		}
		index++
	}
	return out, nil
}

func (b NativeApplicationBrowseBinding) openRoot(ref string) (ApplicationBrowseRoot, *os.File, uint64, error) {
	root := applicationBrowseRootMetadata(ref, b.Owner, b.DataKey, b.ProjectName, applicationSHA(b), b.View)
	id := b.Data
	custodyChanged := applicationError("browse.custody_changed")
	pool, err := applicationBrowseOpenDirectory(id.Mount)
	if err != nil {
		return root, nil, 0, custodyChanged
	}
	defer pool.Close()
	var poolStat unix.Stat_t
	var fsStat unix.Statfs_t
	if unix.Fstat(int(pool.Fd()), &poolStat) != nil || !fModeDirectory(uint32(poolStat.Mode)) ||
		poolStat.Ino != id.PoolInode || poolStat.Mode&0022 != 0 ||
		unix.Fstatfs(int(pool.Fd()), &fsStat) != nil || fmt.Sprintf("%x:%v", fsStat.Type, fsStat.Fsid) != id.Filesystem {
		return root, nil, 0, custodyChanged
	}
	mountID, err := applicationBrowseMountID(int(pool.Fd()))
	if err != nil {
		return root, nil, 0, err
	}
	relative := "."
	if id.Path != id.Mount {
		relative = strings.TrimPrefix(id.Path, id.Mount+string(filepath.Separator))
	}
	allocation, err := applicationBrowseWalkAt(pool, relative, &mountID, unix.O_DIRECTORY)
	if err != nil {
		return root, nil, 0, custodyChanged
	}
	defer allocation.Close()
	var dataStat unix.Stat_t
	if unix.Fstat(int(allocation.Fd()), &dataStat) != nil || !fModeDirectory(uint32(dataStat.Mode)) ||
		dataStat.Ino != id.Inode || dataStat.Uid != id.UID || dataStat.Gid != id.GID || dataStat.Mode&0022 != 0 {
		return root, nil, 0, custodyChanged
	}
	view, err := applicationBrowseWalkAt(allocation, b.View.Subpath, &mountID, unix.O_DIRECTORY)
	if err != nil {
		return root, nil, 0, custodyChanged
	}
	var viewStat unix.Stat_t
	if unix.Fstat(int(view.Fd()), &viewStat) != nil || !fModeDirectory(uint32(viewStat.Mode)) || viewStat.Ino != b.ViewInode {
		view.Close()
		return root, nil, 0, custodyChanged
	}
	root.SourcePath = filepath.Join(id.Path, filepath.FromSlash(b.View.Subpath))
	root.Available = true
	return root, view, mountID, nil
}
