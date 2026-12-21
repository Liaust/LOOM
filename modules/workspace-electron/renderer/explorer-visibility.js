import {isMarkdown} from '../src/file-formats.mjs';
const key = 'explorer-visibility-mode';
const legacyKey = 'explorer-hide-readme-agents';
const names = new Set(['readme.md', 'agents.md']);
const attachments = new Set(('pdf csv tsv canvas base '+
  'png apng jpg jpeg jfif gif webp svg avif heic heif bmp ico tif tiff '+
  'mp3 m4a aac wav flac ogg oga opus aif aiff amr mid midi '+
  'mp4 m4v mov webm mkv avi mpeg mpg '+
  'doc docx odt rtf xls xlsx ods ppt pptx odp epub djvu '+
  'zip 7z rar tar gz bz2 xz').split(' '));
export const explorerVisibilityModes=Object.freeze([
  Object.freeze({id:'off',name:'Off',icon:'eye'}),
  Object.freeze({id:'hide-guides',name:'Hide AGENTS.md and README.md',icon:'eye-off'}),
  Object.freeze({id:'notes',name:'Notes and attachments only',icon:'notebook-text'}),
]);
export const explorerVisibilityMode=value=>explorerVisibilityModes.find(mode=>mode.id===value)||explorerVisibilityModes[0];
export const nextExplorerVisibility=value=>explorerVisibilityModes[(explorerVisibilityModes.indexOf(explorerVisibilityMode(value))+1)%explorerVisibilityModes.length];

export function visibleExplorerEntries(entries, mode) {
  const id=explorerVisibilityMode(mode).id;if(id==='off')return entries;
  return entries.filter(entry=>{
    if(entry.kind!=='file'||entry.root_ref)return true;
    const name=entry.name.toLowerCase();
    if(names.has(name))return false;
    return id==='hide-guides'||isMarkdown(name)||attachments.has(name.split('.').at(-1));
  });
}

export function loadExplorerVisibility(storage) {
  try {
    const value=storage.getItem(key);
    return value==null?(storage.getItem(legacyKey)==='true'?'hide-guides':'off'):explorerVisibilityMode(value).id;
  } catch { return 'off'; }
}

export function saveExplorerVisibility(storage, mode) {
  if(!explorerVisibilityModes.some(value=>value.id===mode))throw Error('Unknown file filter');
  storage.setItem(key, mode);
}
