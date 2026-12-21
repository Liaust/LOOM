import {HighlightStyle,syntaxHighlighting,LanguageDescription} from '@codemirror/language';
import {languages} from '@codemirror/language-data';
import {oneDarkHighlightStyle} from '@codemirror/theme-one-dark';
import {tags} from '@lezer/highlight';
import {editorLanguage} from '../src/file-formats.mjs';
import {highlightActiveLine} from '@codemirror/view';
import {activeVira,variantFor} from './vira-appearance.js';

export const syntaxThemes=[{id:'one-dark',name:'One Dark'},{id:'contrast',name:'High contrast'}];
const contrast=HighlightStyle.define([
  {tag:tags.keyword,color:'#ff8cb6'},{tag:[tags.name,tags.propertyName],color:'#dce3ed'},
  {tag:[tags.function(tags.variableName),tags.labelName],color:'#8dccff'},
  {tag:[tags.string,tags.special(tags.string)],color:'#b5e69d'},
  {tag:[tags.number,tags.bool,tags.null],color:'#ffd08c'},
  {tag:[tags.typeName,tags.className],color:'#e4c2ff'},
  {tag:tags.comment,color:'#919ca9',fontStyle:'italic'},
  {tag:tags.invalid,color:'#ff817e',textDecoration:'underline'},
]);
const proseTags=new Set([tags.heading,tags.heading1,tags.heading2,tags.heading3,tags.heading4,tags.heading5,tags.heading6,tags.link,tags.url,tags.emphasis,tags.strong,tags.strikethrough,tags.monospace,tags.contentSeparator,tags.list]);
// TextMate and Lezer have different vocabularies; map common semantic families,
// retaining CodeMirror's maintained language parsers and Markdown presentation.
export function viraHighlight(variant,{disableItalics=false}={}){
  const mappings=[
    ['comment',tags.comment],[['keyword.control','keyword.other','keyword'],tags.keyword],['storage.type',tags.definitionKeyword],
    ['string',tags.string],['constant.numeric',tags.number],['constant.language.boolean',tags.bool],
    ['constant.language',tags.null],['variable',tags.variableName],['variable.parameter',tags.local(tags.variableName)],
    ['entity.name.function',tags.function(tags.variableName)],['support.function',tags.function(tags.variableName)],
    ['entity.name.type',tags.typeName],['entity.name.class',tags.className],['support.type',tags.typeName],
    ['entity.name.tag',tags.tagName],['entity.other.attribute-name',tags.attributeName],['support.type.property-name',tags.propertyName],
    ['keyword.operator',tags.operator],['punctuation',tags.punctuation],['constant.character.escape',tags.escape],['invalid',tags.invalid],
  ];
  const specs=[];
  for(const [targets,tag]of mappings){let best;
    for(const scope of Array.isArray(targets)?targets:[targets]){let rank=-1;
      for(const token of variant?.tokens||[]){const scopes=(Array.isArray(token.scope)?token.scope:String(token.scope||'').split(',')).map(s=>s.trim()).filter(s=>s&&!/\s/.test(s));
        for(const candidate of scopes){const score=scope===candidate?1000:scope.startsWith(candidate+'.')?candidate.length:candidate.startsWith(scope+'.')?1:-1;
          if(score>=0&&score>=rank){best=token.settings;rank=score;}}}
      if(best)break;
    }
    if(best){const spec={tag};if(/^#[\da-f]{6}([\da-f]{2})?$/i.test(best.foreground||''))spec.color=best.foreground;
      if(!disableItalics&&best.fontStyle?.split(' ').includes('italic'))spec.fontStyle='italic';
      if(best.fontStyle?.split(' ').includes('bold'))spec.fontWeight='bold';specs.push(spec);}
  }
  return HighlightStyle.define(specs);
}
export function syntaxTheme(id,rich=false){
  const vira=activeVira();const style=vira?.prefs.syntax?viraHighlight(variantFor(vira.pack,vira.prefs),vira.prefs):id==='contrast'?contrast:oneDarkHighlightStyle;
  const highlighting=syntaxHighlighting(rich?HighlightStyle.define(style.specs.flatMap(spec=>{const tag=(Array.isArray(spec.tag)?spec.tag:[spec.tag]).filter(t=>!proseTags.has(t));return tag.length?[{...spec,tag}]:[];})):style);
  return vira?[highlighting,highlightActiveLine()]:highlighting;
}
export async function languageSupport(path){
  const language=editorLanguage(path),aliases={yaml:'YAML',json:'JSON',csharp:'C#',cpp:'C++',c:'C',shell:'Shell',objectivec:'Objective-C',plaintext:''};
  const description=LanguageDescription.matchFilename(languages,path.split('/').pop())||languages.find(item=>item.name.toLowerCase()===(aliases[language]||language).toLowerCase());
  return description?description.load():[];
}
