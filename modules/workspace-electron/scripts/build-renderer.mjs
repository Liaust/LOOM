import {cp,mkdir,readFile,writeFile} from 'node:fs/promises';
import {randomBytes} from 'node:crypto';
import {fileURLToPath} from 'node:url';
import path from 'node:path';

const script=fileURLToPath(import.meta.url);
const root=path.resolve(path.dirname(script),'..');

export async function buildRenderer({sourceRoot=root,output=path.join(root,'dist','renderer'),
  dependencies=path.join(sourceRoot,'node_modules'),fresh=false,bundle}={}){
  await mkdir(output,fresh?{mode:0o700}:{recursive:true});
  const build=bundle??(await import('esbuild')).build;
  const nonce=randomBytes(24).toString('base64');
  const renderer=path.join(sourceRoot,'renderer');
  const options={absWorkingDir:sourceRoot,bundle:true,platform:'browser',target:'chrome145'};
  if(fresh)Object.assign(options,{metafile:true,nodePaths:[dependencies]});
  for(const [name,format] of [['app.js','esm'],['capture.js','esm'],['theme-bootstrap.js','iife'],['csv-worker.js','esm']]){
    const define=['app.js','capture.js'].includes(name)?{__LOOM_EDITOR_NONCE__:JSON.stringify(nonce)}:{};
    const result=await build({...options,entryPoints:[path.join(renderer,name)],outfile:path.join(output,name),format,define});
    if(fresh){
      for(const input of Object.keys(result.metafile.inputs)){
        const file=path.resolve(sourceRoot,input);
        if(![sourceRoot,dependencies].some(directory=>file.startsWith(`${directory}${path.sep}`))){
          throw Error('Package renderer resolved a file outside its staged inputs.');
        }
      }
    }
  }

  const html=(await readFile(path.join(renderer,'index.html'),'utf8'))
    .replaceAll('LOOM_EDITOR_STYLE_NONCE',nonce).replaceAll('../node_modules/','../../node_modules/');
  const styles=['styles.css','workspace-qol.css','note-context.css','knowledge-qol.css','project-qol.css','work.css','inbox.css'];
  const css=(await Promise.all(styles.map(name=>readFile(path.join(renderer,name),'utf8'))))
    .join('\n').replaceAll('../assets/','../../assets/');
  await writeFile(path.join(output,'index.html'),html);
  const capture=(await readFile(path.join(renderer,'capture.html'),'utf8')).replaceAll('LOOM_EDITOR_STYLE_NONCE',nonce);
  await writeFile(path.join(output,'capture.html'),capture);
  await writeFile(path.join(output,'styles.css'),css);
  await cp(path.join(renderer,'themes.css'),path.join(output,'themes.css'));
  await cp(path.join(dependencies,'katex','dist','katex.min.css'),path.join(output,'katex.css'));
  await cp(path.join(dependencies,'katex','dist','fonts'),path.join(output,'fonts'),{recursive:true});
  const pdf=path.join(dependencies,'pdfjs-dist');
  await cp(path.join(pdf,'build','pdf.worker.mjs'),path.join(output,'pdf.worker.mjs'));
  for(const [source,destination] of [['cmaps','pdf-cmaps'],['standard_fonts','pdf-fonts'],['wasm','pdf-wasm'],['web/images','pdf-images']]){
    await cp(path.join(pdf,source),path.join(output,destination),{recursive:true});
  }
  // Keep the maintained viewer's CSS isolated from the rest of Workspace.
  const pdfCSS=(await readFile(path.join(pdf,'web','pdf_viewer.css'),'utf8'))
    .replaceAll(':root',':scope').replaceAll('url(images/','url(pdf-images/');
  await writeFile(path.join(output,'pdf-viewer.css'),`@scope (.loom-pdf) {\n${pdfCSS}\n}\n`);
}

if(process.argv[1]&&path.resolve(process.argv[1])===script)await buildRenderer();
