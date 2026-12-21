import {form,confirmAction} from './dialogs.js';

export async function reviewProjectLifecycle({api,flush,notice,changed,saved,current=()=>true}) {
  const op=saved;
  const plan=op.plan,w=plan.workspace;
  const description=[`${w.source.root}/${w.source.relative_path}`,`→ ${w.destination.root}/${w.destination.relative_path}`,'',`${w.inventory_entries} entries · ${w.inventory_bytes.toLocaleString()} bytes`,`${plan.deactivation_actions} runtime actions across ${plan.deactivation_facets} facets.`,op.kind==='restore'?'Restored services and schedules remain inactive.':'Services and schedules are quiesced before the physical move.','Local notes and recovery history are preserved.',`Operation: ${w.operation_id}`,`State: ${op.state}`,op.receipt?`Source phase: ${op.receipt.phase||'Unknown'}`:'',op.error||''].filter(x=>x!==undefined).join('\n');
  if(op.state==='complete'){await form('Project operation complete',[],{submit:'Close',description});return op;}
  if(['rejected','preview'].includes(op.state)){await form('Saved project review',[],{submit:'Close',description});return op;}
  if(!await confirmAction('Recover saved project operation?',description,'Recover this exact operation'))return;
  await flush();
  const result=await api.action({kind:'project-lifecycle-recover',id:op.id});
  if(!current())return result;
  if(result.state==='complete'){await changed(result);notice(result.kind==='restore'?'Project restored · runtime inactive':'Project archived · local copies preserved');}
  else await form('Project operation needs review',[],{submit:'Close',description:`${result.error||'Main retained an incomplete operation.'}\n\nOperation: ${w.operation_id}\nSource phase: ${result.receipt?.phase||'Not confirmed'}\n\nUse Saved project operations to inspect and recover this exact request. No automatic replay was started.`});
  return result;
}
