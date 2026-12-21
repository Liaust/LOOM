export const pdfFrameHeight=height=>Math.max(160,Math.min(1600,height||420));
export const attachmentFrameSpacing=58;

export function imageFrameStyle(width,height,maxHeight){
  if(!Number.isFinite(width)||!Number.isFinite(height)||width<=0||height<=0)return null;
  return {width:`min(100%, ${width}px)`,aspectRatio:`${width} / ${height}`,...(maxHeight?{maxHeight:`${maxHeight}px`}:{})};
}
