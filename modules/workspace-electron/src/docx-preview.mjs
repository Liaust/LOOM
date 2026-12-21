import yauzl from 'yauzl';
import mammoth from 'mammoth';
import {Worker} from 'node:worker_threads';

export const DOCX_LIMITS=Object.freeze({input:20*1024**2,entry:8*1024**2,expanded:48*1024**2,entries:2048,html:8*1024**2,timeout:15000});

export async function validateDocx(buffer,limits=DOCX_LIMITS){
 if(!Buffer.isBuffer(buffer)||buffer.length>limits.input)throw Error('Word preview supports documents up to 20 MiB. Save the original to open it externally.');
 const zip=await new Promise((resolve,reject)=>yauzl.fromBuffer(buffer,{lazyEntries:true,validateEntrySizes:true,strictFileNames:true},(error,value)=>error?reject(error):resolve(value)));
 const names=new Set();let expanded=0,entries=0;
 try{
  await new Promise((resolve,reject)=>{
   let settled=false;const fail=error=>{if(!settled){settled=true;zip.close();reject(error);}};
   zip.on('error',fail);zip.on('end',()=>{if(!settled){settled=true;resolve();}});
   zip.on('entry',entry=>{
    if(settled)return;
    const name=entry.fileName;
    if(++entries>limits.entries||names.has(name)||entry.generalPurposeBitFlag&1||!['0','8'].includes(String(entry.compressionMethod))||entry.uncompressedSize>limits.entry||(expanded+=entry.uncompressedSize)>limits.expanded||/(?:^|\/)vbaProject\./i.test(name))return fail(Error('This Word archive exceeds preview safety limits or contains unsupported active/encrypted content.'));
    names.add(name);if(name.endsWith('/')){zip.readEntry();return;}
    zip.openReadStream(entry,(error,stream)=>{
     if(error)return fail(error);let bytes=0;
     stream.on('error',fail);stream.on('data',chunk=>{bytes+=chunk.length;if(bytes>entry.uncompressedSize||bytes>limits.entry){stream.destroy();fail(Error('Word archive expansion exceeds its declared size.'));}});
     stream.on('end',()=>{if(!settled){if(bytes!==entry.uncompressedSize)return fail(Error('Word archive member is incomplete.'));zip.readEntry();}});
    });
   });zip.readEntry();
  });
 }finally{zip.close();}
 if(!names.has('[Content_Types].xml')||!names.has('word/document.xml'))throw Error('This is not a supported DOCX document.');
 return {entries,expanded};
}

export async function convertDocx(buffer){
 await validateDocx(buffer);
 const result=await mammoth.convertToHtml({buffer},{externalFileAccess:false,includeEmbeddedStyleMap:false,convertImage:mammoth.images.imgElement(async()=>({src:''}))});
 if(Buffer.byteLength(result.value)>DOCX_LIMITS.html)throw Error('The rendered Word document exceeds the preview limit.');
 return {html:result.value,messages:result.messages.slice(0,20).map(m=>String(m.message).slice(0,300)),qualification:'Read-only reading preview. Page layout and images may differ; the original is unchanged.'};
}

let active=0;
export function docxPreview(buffer){
 if(active>=2)return Promise.reject(Error('Another Word preview is still opening. Try again shortly.'));
 if(buffer.length>DOCX_LIMITS.input)return Promise.reject(Error('Word preview supports documents up to 20 MiB.'));
 active++;
 return new Promise((resolve,reject)=>{
  let worker;try{worker=new Worker(new URL('./docx-worker.mjs',import.meta.url),{resourceLimits:{maxOldGenerationSizeMb:256,maxYoungGenerationSizeMb:32}});}catch(error){active--;reject(error);return;}let ended=false;
  const finish=(error,result)=>{if(ended)return;ended=true;active--;clearTimeout(timer);void worker.terminate();if(error)reject(error);else resolve(result);};
  const timer=setTimeout(()=>finish(Error('Word preview timed out. Open the original externally.')),DOCX_LIMITS.timeout);
  worker.once('error',error=>finish(error));worker.once('exit',code=>{if(!ended)finish(Error(`Word preview stopped (${code}). Original unchanged.`));});
  worker.once('message',value=>finish(value.error?Error(value.error):null,value.result));worker.postMessage(buffer);
 });
}

export async function readPreviewResponse(response,size,limits=DOCX_LIMITS){
 if(!response.ok)throw Error('The source changed or is unavailable. Reopen the file.');
 if(!Number.isSafeInteger(size)||size<0||size>limits.input){await response.body?.cancel();throw Error('Word preview supports documents up to 20 MiB.');}
 const chunks=[];let count=0;const reader=response.body.getReader();
 try{for(;;){const {value,done}=await reader.read();if(done)break;count+=value.length;if(count>size||count>limits.input){await reader.cancel();throw Error('The source exceeds its preview size.');}chunks.push(Buffer.from(value));}}
 finally{reader.releaseLock();}
 if(count!==size)throw Error('The document source is incomplete. Reopen the file.');
 return Buffer.concat(chunks,count);
}
