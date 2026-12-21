import {parentPort} from 'node:worker_threads';
import {convertDocx} from './docx-preview.mjs';
parentPort.once('message',async bytes=>{
 try{parentPort.postMessage({result:await convertDocx(Buffer.from(bytes))});}
 catch(error){parentPort.postMessage({error:error.message});}
});
