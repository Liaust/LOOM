const cleanPath = value => value.split('/').every(part => part && part !== '.' && part !== '..');

// Paths copied from a native shell must belong to the explicitly selected
// workspace. The file owner still checks access when the client opens it.
export function exactFileLocation(input, workspace) {
  if (!workspace?.ref || workspace.available === false) throw Error('Choose an available workspace first.');
  if (typeof input !== 'string' || /[\u0000-\u001f\u007f\\]/u.test(input) || input.length > 4096) {
    throw Error('Enter one file path.');
  }
  let relative = input;
  if (input.startsWith('/')) {
    const base = typeof workspace.source_path === 'string' ? workspace.source_path.replace(/\/+$/, '') : '';
    if (!base?.startsWith('/') || !input.startsWith(base + '/')) {
      throw Error('This path is outside the selected workspace. Choose the workspace that owns it.');
    }
    relative = input.slice(base.length + 1);
  }
  if (!cleanPath(relative)) throw Error('Enter the exact file path within the selected workspace.');
  if (workspace.path && relative !== workspace.path && !relative.startsWith(workspace.path + '/')) {
    throw Error('This path is outside the folder granted to this workspace.');
  }
  return {root:workspace.ref, path:relative};
}

export async function openExactFile({currentWorkspace, prompt, open}) {
  const workspace = currentWorkspace();
  if (!workspace || workspace.available === false) throw Error('Choose an available Files workspace first.');
  const {label,...binding} = workspace;
  const value = await prompt(label);
  if (!value) return;
  const current = currentWorkspace();
  if (!current || ['ref','source_path','box_id','box_key','path'].some(key => current[key] !== binding[key])) {
    throw Error('The selected workspace changed. Open the path again in its original workspace.');
  }
  const {root,path} = exactFileLocation(value.path,current);
  return open(root,path);
}
