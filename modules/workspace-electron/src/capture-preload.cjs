const { contextBridge, ipcRenderer, webUtils } = require('electron');
const inbox = async input => {
  const result = await ipcRenderer.invoke('workspace:inbox',input);
  if (!result.ok) throw Error(result.error);
  return result.data;
};
contextBridge.exposeInMainWorld('capture',{
  inbox,
  appearance:()=>inbox({action:'appearance'}),
  drop:(files,taskSheet)=>inbox({action:'drop',taskSheet,sources:Array.from(files,file=>webUtils.getPathForFile(file)).filter(Boolean)}),
  ready:()=>inbox({action:'ready'}),
  onEvent:callback=>ipcRenderer.on('workspace:event',(_event,value)=>callback(value))
});
