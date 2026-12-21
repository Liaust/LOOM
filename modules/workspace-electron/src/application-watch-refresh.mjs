export async function refreshApplicationFolders({root, paths}, {state, scopes, model, renderDirectory, renderTree}) {
  const watched = () => new Set(scopes().filter(scope => scope.root === root).map(scope => scope.path));
  const visible = watched();
  const changed = paths.filter(path => visible.has(path));
  if (!changed.length) return;

  const {path, sequence, activeBox} = state;
  const currentDirectory = () => state.sequence === sequence && state.activeBox === activeBox &&
    state.section === 'files' && state.filesView === 'directory' && !state.loading &&
    !state.searchingResults && state.root === root && state.path === path;
  const refresh = model.sourceChanged(root, changed);
  if (currentDirectory() && changed.includes(path)) {
    // Reuse the expanded tree's in-flight read when the same folder is open.
    const page = await model.load(root, path).catch(() => null);
    if (page && !page.offline && currentDirectory() && watched().has(path)) renderDirectory(page);
  }
  await refresh;
  renderTree();
}
