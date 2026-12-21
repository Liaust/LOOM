export function attachmentFile(message,index) {
  return message.attachments?.[index]?.file ??
    message.results?.find(result=>result.attachment===index && result.file)?.file;
}

export async function resolveTaskAttachment(roots,show,{box,id,index}) {
  const root=roots.find(row=>row.box_id===box && (row.ref==='box'||row.ref.startsWith('box:')) && row.available!==false);
  if (!root) throw Error('This Box is not available on this device.');
  const message=await show({action:'show',root:root.ref,box_id:box,id});
  const file=attachmentFile(message,index);
  if (!file?.revision) throw Error('This attachment is no longer available.');
  return file;
}
