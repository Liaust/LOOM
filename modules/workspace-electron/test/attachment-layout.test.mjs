import test from 'node:test';
import assert from 'node:assert/strict';
import {imageFrameStyle,pdfFrameHeight,attachmentFrameSpacing} from '../renderer/attachment-layout.js';

test('decoded image space remains responsive and independent of loaded DOM resources',()=>{
 const style=imageFrameStyle(960,480);
 assert.deepEqual(style,{width:'min(100%, 960px)',aspectRatio:'960 / 480'});
 assert.deepEqual(imageFrameStyle(200,600,260),{width:'min(100%, 200px)',aspectRatio:'200 / 600',maxHeight:'260px'});
 const frame={style:{},children:['decoded-image']};Object.assign(frame.style,style);frame.children=[];
 assert.deepEqual(frame.style,style);
 for(const [w,h]of [[0,480],[960,0],[-1,480],[Infinity,100],[NaN,100]])assert.equal(imageFrameStyle(w,h),null);
});
test('PDF rendering and estimates share the same height bounds and internal spacing',()=>{
 assert.equal(pdfFrameHeight(),420);assert.equal(pdfFrameHeight(80),160);assert.equal(pdfFrameHeight(10000),1600);
 assert.equal(attachmentFrameSpacing,30+14+14);
});
