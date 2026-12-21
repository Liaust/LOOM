const nonempty = value => typeof value === 'string' && value.length > 0;
const compatible = (saved, observed) => saved === undefined || observed === undefined || saved === observed;

export function scopedNoteSnapshot(source, binding, relative, directory) {
  const file = source?.file;
  return source?.root === binding.root && source.path === relative &&
    (source.box_id === undefined || source.box_id === binding.box_id) &&
    (source.box_key === undefined || source.box_key === binding.box_key) &&
    typeof source.exists === 'boolean' && nonempty(source.base_id) && nonempty(source.generation) &&
    nonempty(file?.file_id) && (file.entry_kind === undefined || file.entry_kind === (directory ? 'directory' : '')) &&
    (file.path_version === undefined || Number.isSafeInteger(file.path_version) && file.path_version >= 0) &&
    (!source.exists || !file.deleted && !file.retained);
}

export function sameNoteIdentity(saved, observed) {
  return saved?.root === observed.root && saved.path === observed.path &&
    saved.generation === observed.generation && saved.file?.file_id === observed.file.file_id &&
    // Main omits path_version for an identity that has never moved.
    (saved.file.path_version ?? 0) === (observed.file.path_version ?? 0) &&
    compatible(saved.file.collection_id, observed.file.collection_id) &&
    compatible(saved.file.relative_path, observed.file.relative_path);
}
