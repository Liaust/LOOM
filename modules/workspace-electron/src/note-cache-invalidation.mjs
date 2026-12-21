import path from 'node:path';

// A file receipt only changes its containing listing. A move also invalidates
// cached descendants, without evicting unrelated folders or another Box.
export function invalidateNoteDirectories(cache,event){
  if(!event.root||typeof event.path!=='string'){cache.clear();return;}
  const paths=[event.path,event.previousPath].filter(Boolean);
  const parents=new Set(paths.map(p=>{const parent=path.posix.dirname(p);return parent==='.'?'':parent;}));
  for(const key of cache.keys()){
    const [root,folder]=JSON.parse(key);
    if(root===event.root&&(!event.path||parents.has(folder)||paths.some(p=>folder===p||folder.startsWith(p+'/'))))cache.delete(key);
  }
}
