export function recentProjects(storage, root='box') {
  try {
    const saved=storage.getItem(`loom.recentProjects:${root}`);
    const value=JSON.parse(saved??(root==='box'?storage.getItem('loom.recentProjects'):null)??'[]');
    return Array.isArray(value)?value.filter(item=>typeof item.id==='string'&&typeof item.name==='string').slice(0,8):[];
  } catch { return []; }
}

export function rememberProject(storage, root, item) {
  storage.setItem(`loom.recentProjects:${root}`,JSON.stringify([{id:item.id,name:item.name,visitedAt:new Date().toISOString()},...recentProjects(storage,root).filter(value=>value.id!==item.id)].slice(0,8)));
}

export function pinnedProjects(storage,root='box'){
 try{const items=JSON.parse(storage.getItem(`loom.pinnedProjects:${root}`)||'[]');return Array.isArray(items)?items.filter(item=>typeof item.id==='string'&&typeof item.name==='string').slice(0,24):[];}catch{return [];}
}
export function togglePinnedProject(storage,root,item){
 const items=pinnedProjects(storage,root),pinned=items.some(p=>p.id===item.id);
 storage.setItem(`loom.pinnedProjects:${root}`,JSON.stringify(pinned?items.filter(p=>p.id!==item.id):[{id:item.id,name:item.name},...items].slice(0,24)));
 return !pinned;
}
