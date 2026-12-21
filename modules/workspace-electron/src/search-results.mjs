export function visibleFilenameItems(items, query) {
  const hits = [], suggestions = [];
  for(const item of items){
    if(item.group==='Filename matches')hits.push(item);
    else if(`${item.label} ${item.hint}`.toLowerCase().includes(query))suggestions.push(item);
  }
  return [...hits,...suggestions.slice(0,Math.max(0,60-hits.length))];
}

export function mergeSearchHits(working,indexed){
  const result=new Map();for(const hit of [...working,...indexed]){const key=JSON.stringify([hit.root,hit.relative_path]);if(!result.has(key))result.set(key,hit);}return [...result.values()];
}

export function openSearchHit(hit,scopeRoot,intent,open){
  return open(hit.relative_path,hit.root||scopeRoot,{
    ...intent,boxId:hit.box_id,pdfCitation:hit.origin==='indexed'?hit.pdfCitation:undefined
  });
}

export function filenameFailurePage(error){
  if(error?.code!=='files.cursor_invalid')return null;
  return {entries:[],has_more:false,next_cursor:'',restart_required:true,notice:'Folders changed during this search. Known matches remain available; restart filename search to continue.'};
}
