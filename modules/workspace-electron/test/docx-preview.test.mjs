import test from 'node:test';
import assert from 'node:assert/strict';
import JSZip from 'jszip';
import {validateDocx,convertDocx,docxPreview,readPreviewResponse,DOCX_LIMITS} from '../src/docx-preview.mjs';
import {DocumentPreview} from '../renderer/document-preview.js';

test('the read-only Word viewer participates in safe navigation and save lifecycle',()=>{
 const view=Object.create(DocumentPreview.prototype);
 assert.doesNotThrow(()=>view.flush());
 view.destroy();assert.equal(view.destroyed,true);
 assert.doesNotThrow(()=>view.flush());
});

export async function wordFixture(){
 const zip=new JSZip();
 zip.file('[Content_Types].xml','<?xml version="1.0"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>');
 zip.file('_rels/.rels','<?xml version="1.0"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>');
 zip.file('word/document.xml','<?xml version="1.0"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body><w:p><w:pPr><w:pStyle w:val="Heading1"/></w:pPr><w:r><w:t>Workspace preview</w:t></w:r></w:p><w:p><w:r><w:t>Original document remains unchanged.</w:t></w:r></w:p><w:tbl><w:tr><w:tc><w:p><w:r><w:t>Name</w:t></w:r></w:p></w:tc><w:tc><w:p><w:r><w:t>Value</w:t></w:r></w:p></w:tc></w:tr></w:tbl></w:body></w:document>');
 return zip;
}
test('Word conversion stays local, semantic and read-only, including the isolated worker',async()=>{
 const bytes=await(await wordFixture()).generateAsync({type:'nodebuffer',compression:'DEFLATE'}),copy=Buffer.from(bytes);
 const info=await validateDocx(bytes);assert.ok(info.entries>=3);
 const result=await convertDocx(bytes);assert.match(result.html,/Workspace preview/);assert.match(result.html,/<table>/);assert.match(result.qualification,/original is unchanged/);assert.deepEqual(bytes,copy);
 assert.equal((await docxPreview(bytes)).html,result.html);
});
test('bounded archive validation rejects expansion, count, active content and malformed inputs',async()=>{
 const zip=await wordFixture(),bytes=await zip.generateAsync({type:'nodebuffer'});
 await assert.rejects(validateDocx(bytes,{...DOCX_LIMITS,expanded:10}),/safety limits/);
 await assert.rejects(validateDocx(bytes,{...DOCX_LIMITS,entries:1}),/safety limits/);
 zip.file('word/vbaProject.bin','active');await assert.rejects(validateDocx(await zip.generateAsync({type:'nodebuffer'})),/active/);
 await assert.rejects(validateDocx(Buffer.from('not a zip')));
 await assert.rejects(validateDocx(bytes,{...DOCX_LIMITS,input:1}),/20 MiB/);
});
test('source reads are bounded by declared size and reject changed/incomplete content',async()=>{
 const ok=await readPreviewResponse(new Response('hello'),5);assert.equal(ok.toString(),'hello');
 await assert.rejects(readPreviewResponse(new Response('hello'),4),/exceeds/);
 await assert.rejects(readPreviewResponse(new Response('hello'),6),/incomplete/);
 await assert.rejects(readPreviewResponse(new Response('changed',{status:409}),7),/source changed/);
});
