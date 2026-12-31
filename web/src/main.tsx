import React,{useEffect,useRef,useState} from 'react';
import {createRoot} from 'react-dom/client';
import {api,APIError,ArticleDetail,Card,Edition,EditionCoverage,EditionDetail,EditionDiff,EditionItem,EditionVersion,Feedback,Feed,Home,Preferences,Topic} from './api';
import './style.css';

const time=(s?:string|null)=>s?new Date(s).toLocaleString('zh-CN',{hour12:false}):'未知';
const labels:Record<string,string>={unseen:'未见',seen:'已浏览',read:'已读',queued:'等待执行',running:'执行中',succeeded:'成功',partial:'部分失败',failed:'失败',cancelled:'已取消',pending:'处理中',unknown:'用量未知',invalid_output:'输出校验失败',unavailable:'原文不可用'};
const dims:Record<string,string>={relevance:'相关性',interest:'兴趣',importance:'重要性',quality:'质量',novelty:'新颖性',freshness:'时效性'};
const reasonLabels:Record<string,string>={too_shallow:'太浅',disliked_source:'不喜欢来源',duplicate:'重复',known:'已知',irrelevant:'无关',other:'其他'};
const roleLabels:Record<string,string>={primary:'主条目',duplicate:'重复转载',related:'相关报道',independent:'独立观点'};
const runKinds:Record<string,string>={topic_draft:'AI 主题草稿',subscription:'订阅采集',search:'主动搜索',discovery:'来源发现',backfill:'历史回溯',deep_analysis:'按需深度分析'};
const triggerLabels:Record<string,string>={manual:'手动',scheduled:'定时',retry:'重试',replay:'单步重跑'};
const taskLabels:Record<string,string>={standard_analysis:'标准分析',relevance:'相关性评分',event_compare:'事件比较',deep_analysis:'深度分析',brief:'简报生成',topic_draft:'主题草稿',search_plan:'搜索计划'};
const runKindOptions=[['subscription','订阅采集'],['search','主动搜索'],['discovery','来源发现'],['backfill','历史回溯'],['top10','Top 10'],['brief','简报'],['deep_analysis','深度分析'],['topic_draft','AI 主题草稿']];
const scheduleKinds:Record<string,string>={subscription:'订阅采集',search:'主动搜索',discovery:'来源发现',top10:'Top 10',brief:'简报'};
const coverageLabels:Record<string,string>={ok:'正常',partial:'部分失败',pending:'待采集',not_applicable:'不适用',failed:'失败'};
const editionKindLabels:Record<string,string>={top10:'Top 10',brief:'AI 简报'};
const editionStatusLabels:Record<string,string>={published:'已发布',partial:'部分发布'};
const generationLabels:Record<string,string>={succeeded:'已生成',failed:'生成失败',skipped_empty:'无可用内容'};
const groupLabels:Record<string,string>={tags:'标签',types:'类型',depths:'深度',sources:'来源'};
const defaultWeights:Record<string,number>={relevance:25,interest:30,importance:15,quality:10,novelty:10,freshness:10};
const connectors=[['rss','RSS / Atom'],['web','静态网页'],['arxiv','arXiv'],['academic','学术目录（DBLP / VLDB / SIGMOD）'],['github','GitHub'],['hackernews','Hacker News']];
const toLocalInput=(d:Date)=>new Date(d.getTime()-d.getTimezoneOffset()*60000).toISOString().slice(0,16);

type SearchForm={q:string;topic_id:string;label:string;author:string;source_id:string;state:string;saved:string;liked:string;disliked:string;origin:string;from:string;to:string;min_score:string;max_score:string;sort:string};
const emptySearch:SearchForm={q:'',topic_id:'',label:'',author:'',source_id:'',state:'',saved:'',liked:'',disliked:'',origin:'',from:'',to:'',min_score:'',max_score:'',sort:'score_desc'};

const prefLines=(m?:Record<string,number>)=>m?Object.entries(m).map(([k,v])=>`${k}=${Number(v.toFixed(2))}`).join('\n'):'';
const prefSummary=(v?:{tags?:Record<string,number>;types?:Record<string,number>;depths?:Record<string,number>;sources?:Record<string,number>})=>{
 if(!v)return '暂无证据';
 const parts=Object.entries(groupLabels).map(([g,n])=>{const vals=v[g as keyof typeof v]||{};const keys=Object.keys(vals);return keys.length?`${n}：${keys.map(k=>`${k} ${Math.round(vals[k])}`).join('、')}`:''}).filter(Boolean);
 return parts.length?parts.join('；'):'暂无证据';
};
function parsePrefLines(text:string):Record<string,number>{
 const out:Record<string,number>={};
 for(const raw of text.split('\n')){
  const line=raw.trim(); if(!line)continue;
  const idx=line.lastIndexOf('='); if(idx<=0)throw new Error('偏好格式应为 key=数值');
  const key=line.slice(0,idx).trim(); const val=Number(line.slice(idx+1).trim());
  if(!key||Number.isNaN(val)||val<0||val>100)throw new Error('偏好数值须在 0–100');
  out[key]=val;
 }
 return out;
}

function ScoreExplanation({scores,detail,explanation,topicName,exploration,version}:{scores?:Record<string,number|null>;detail?:Card['score_detail'];explanation?:string;topicName?:string;exploration?:boolean;version?:string}){
 return <div className="expanded-section"><h3>评分解释</h3>
  {explanation&&<p>{explanation}</p>}
  <div className="dimensions">{Object.entries(scores||{}).map(([k,v])=><span key={k}>{dims[k]||k}<strong>{v===null||v===undefined?'暂无依据':Math.round(v)}</strong></span>)}</div>
  <p className="muted">归属主题：{topicName||'未知'} · 权重版本：{detail?.weight_version||version||'未知'}{exploration?' · 探索推荐':''}</p>
  {detail?.missing&&detail.missing.length>0&&<p className="muted">缺失维度（不计入分母）：{detail.missing.map(k=>dims[k]||k).join('、')}</p>}
  {detail?.relevance_reason&&<p className="muted">相关性理由：{detail.relevance_reason}</p>}
  {detail?.novelty_note&&<p className="muted">{detail.novelty_note}</p>}
  {detail?.fallback&&<p className="muted">{detail.fallback_reason||'有效维度权重为零，已回退到相关性'}</p>}
  {detail?.weights&&<p className="muted">当前权重：{Object.entries(detail.weights).map(([k,v])=>`${dims[k]||k} ${v}`).join(' · ')}</p>}
 </div>;
}

function DeepPanel({deep}:{deep?:ArticleDetail['deep_analysis']}){
 if(!deep)return null;
 if(deep.status==='succeeded'&&deep.result){
  const r=deep.result;
  return <div className="expanded-section"><h3>深度分析</h3>
   {deep.limitation&&<p className="notice">{deep.limitation}</p>}
   <p><strong>问题背景：</strong>{r.background}</p>
   <p><strong>方法：</strong>{r.method}</p>
   <p><strong>证据：</strong>{r.evidence}</p>
   <p><strong>局限：</strong>{r.limitations}</p>
   {Array.isArray(r.related)&&r.related.length>0&&<p><strong>相关条目：</strong>{r.related.join('；')}</p>}
   <p className="muted">证据片段：{(r.evidence_refs||[]).join('、')} · 范围：{r.basis==='full'?'原文':'摘要'}</p>
  </div>;
 }
 return <div className="expanded-section"><h3>深度分析</h3><p className="muted">{deep.error||deep.limitation||'暂无深度分析结果'}</p></div>;
}

function FeedbackControls({feedback,topicID,offline,onFeedback,showScope=true}:{feedback:Feedback[];topicID:string;offline:boolean;onFeedback:(action:'like'|'dislike'|'revoke',reason:string,targetTopic:string,active?:Feedback)=>void;showScope?:boolean}){
 const [reason,setReason]=useState('');
 const [mode,setMode]=useState<'topic'|'global'>('topic');
 const targetTopic=mode==='topic'?topicID:'';
 const scope=targetTopic?'topic/'+targetTopic:'global';
 const active=feedback.find(f=>f.scope===scope);
 return <>
  <button className={active?.action==='like'?'selected':''} disabled={offline} onClick={()=>active?.action==='like'?onFeedback('revoke','',targetTopic,active):onFeedback('like','',targetTopic)}>赞</button>
  <button className={active?.action==='dislike'?'selected':''} disabled={offline} onClick={()=>active?.action==='dislike'?onFeedback('revoke','',targetTopic,active):onFeedback('dislike',reason,targetTopic)}>踩</button>
  <button disabled={offline||!active} onClick={()=>active&&onFeedback('revoke','',targetTopic,active)}>撤销</button>
  {showScope&&<select aria-label="反馈范围" value={mode} onChange={e=>setMode(e.target.value as 'topic'|'global')}><option value="topic">反馈到当前主题</option><option value="global">反馈到全局</option></select>}
  <select aria-label="点踩原因" value={reason} onChange={e=>setReason(e.target.value)}><option value="">原因（可选）</option>{Object.entries(reasonLabels).map(([v,n])=><option key={v} value={v}>{n}</option>)}</select>
 </>;
}

function ArticleCard({card,opened,onToggle,onState,onFeedback,onDeep,offline,trackSeen,defaultTopicID,detailVersion,readerMode}:{card:Card;opened:string|null;onToggle:(id:string)=>void;onState:(card:Card,patch:object)=>Promise<any>|void;onFeedback:(card:Card,action:'like'|'dislike'|'revoke',reason:string,topicID:string,active?:Feedback)=>void;onDeep:(card:Card)=>void;offline:boolean;trackSeen?:boolean;defaultTopicID?:string;detailVersion?:number;readerMode?:boolean}){
 const [detail,setDetail]=useState<ArticleDetail|null>(null);
 const feedbackTopic=defaultTopicID||card.score_topic_id||card.topics[0]?.id||'';
 const topicName=card.topics.find(t=>t.id===card.score_topic_id)?.name||card.topics[0]?.name||'未知';
 useEffect(()=>{if(opened!==card.article_id)return;let alive=true;api<ArticleDetail>('/articles/'+card.article_id).then(d=>{if(alive)setDetail(d)}).catch(()=>{});return()=>{alive=false}},[opened,card.article_id,detailVersion]);
 return <article className="card" data-article={trackSeen?card.article_id:undefined}>
  <div className="card-heading"><span className="score" title="评分">{Math.round(card.score)}</span><div><button className="article-title" onClick={()=>{onToggle(card.article_id);void onState(card,{state:'read'})}}>{card.title_zh}</button><div className="original">{card.title_original}</div></div></div>
  <div className="meta"><span>{card.topics.map(t=>t.name).join(' / ')}</span><span>{time(card.published_at)}</span><span>{labels[card.state]}</span>{card.exploration&&<span className="tag">探索</span>}{card.origin==='backfill'&&<span className="tag">回溯</span>}{card.origin==='search'&&<span className="tag">搜索命中</span>}{card.event_id&&<span className="tag">{roleLabels[card.event_role||'']||'事件'}</span>}<span className="tag">摘要证据</span></div>
  <div className="tags">{card.labels.map(l=><span className="tag" key={l}>{l}</span>)}</div>
  <p className="summary">{card.summary_zh}</p>
  {opened===card.article_id&&<div className="expanded">
   <ScoreExplanation scores={card.scores} detail={card.score_detail} explanation={card.explanation} topicName={topicName} exploration={card.exploration} version={card.score_version}/>
   <div className="expanded-section"><h3>事件关联</h3>{card.event_id?<p>{card.event_title||'未命名事件'} · {roleLabels[card.event_role||'']||card.event_role}{card.event_delta?` · ${card.event_delta}`:''}</p>:<p className="muted">暂无关联事件</p>}{(card.related||[]).length>0&&<ul>{(card.related||[]).map(r=><li key={r.article_id}>{r.title_zh||r.title_original} <span className="tag">{roleLabels[r.role]||r.role}</span>{r.delta_note?` · ${r.delta_note}`:''}</li>)}</ul>}</div>
   <p className="muted">信息来源：{card.sources.map(s=>{try{return new URL(s.url).hostname}catch{return s.url}}).join('、')}</p>
   <DeepPanel deep={detail?.deep_analysis}/>
  </div>}
  <div className="card-actions">
   <button aria-label={card.saved?'取消收藏':'收藏'} className={card.saved?'selected':''} disabled={offline} onClick={()=>void onState(card,{saved:!card.saved})}>{card.saved?'★ 已收藏':'☆ 收藏'}</button>
   <button disabled={offline} onClick={()=>void onState(card,{state:card.state==='read'?'unseen':'read',manual:true})}>{card.state==='read'?'标为未见':'标为已读'}</button>
   <FeedbackControls feedback={card.feedback||[]} topicID={feedbackTopic} offline={offline} onFeedback={(action,reason,targetTopic,active)=>onFeedback(card,action,reason,targetTopic,active)}/>
   <button disabled={offline} onClick={()=>onDeep(card)}>深度分析</button>
   <span className="grow"/>
   <a href={card.canonical_url} target="_blank" rel="noopener noreferrer" onClick={()=>void onState(card,{state:'read',opened:true})}>原文 ↗</a>
   {!readerMode&&<button onClick={()=>{onToggle(card.article_id);void onState(card,{state:'read'})}}>{opened===card.article_id?'收起':'评分详情'}</button>}
  </div>
 </article>;
}

function ArticleReader({id,offline,detailVersion,onState,onFeedback,onDeep,onSelect}:{id:string|null;offline:boolean;detailVersion:number;onState:(card:Card,patch:object)=>Promise<any>|void;onFeedback:(card:Card,action:'like'|'dislike'|'revoke',reason:string,topicID:string,active?:Feedback)=>void;onDeep:(card:Card)=>void;onSelect:(id:string)=>void}){
 const [detail,setDetail]=useState<ArticleDetail|null>(null);
 useEffect(()=>{if(!id){setDetail(null);return}let alive=true;api<ArticleDetail>('/articles/'+id).then(d=>{if(alive)setDetail(d)}).catch(()=>{});return()=>{alive=false}},[id,detailVersion]);
 if(!id)return <div className="panel reader-detail"><h2>阅读详情</h2><p className="muted">选择左侧文章查看评分解释、事件关联与深度分析。</p></div>;
 if(!detail)return <div className="panel reader-detail">正在加载文章…</div>;
 const primary=(detail.topic_scores||[])[0];
 const topicID=detail.score_topic_id||detail.topics?.[0]?.id||'';
 return <div className="panel reader-detail">
  <div className="card-heading"><span className="score">{Math.round(primary?.score??detail.score??0)}</span><div><h2 className="reader-title">{detail.title_zh}</h2><div className="original">{detail.title_original}</div></div></div>
  <div className="meta"><span>{(detail.topics||[]).map(t=>t.name).join(' / ')}</span><span>{time(detail.published_at)}</span><span>{labels[detail.state]}</span><span>{detail.saved?'已收藏':'未收藏'}</span></div>
  <div className="tags">{(detail.labels||[]).map(l=><span className="tag" key={l}>{l}</span>)}</div>
  <p className="summary">{detail.summary_zh}</p>
  {primary&&<ScoreExplanation scores={primary.scores} detail={primary.score_detail} explanation={primary.explanation} topicName={primary.topic_name} version={primary.score_version}/>}
  <div className="expanded-section"><h3>事件关联</h3>{detail.event?<p>{detail.event.title} · {roleLabels[detail.event.role]||detail.event.role}{detail.event.delta_note?` · ${detail.event.delta_note}`:''}</p>:<p className="muted">暂无关联事件</p>}{detail.event?.related?.length?<ul>{detail.event.related.map(r=><li key={r.article_id}><button className="link-button" onClick={()=>onSelect(r.article_id)}>{r.title_zh||r.title_original}</button> <span className="tag">{roleLabels[r.role]||r.role}</span>{r.delta_note?` · ${r.delta_note}`:''}</li>)}</ul>:null}</div>
  <DeepPanel deep={detail.deep_analysis}/>
  <div className="card-actions">
   <button aria-label={detail.saved?'取消收藏':'收藏'} className={detail.saved?'selected':''} disabled={offline} onClick={()=>void onState(detail,{saved:!detail.saved})}>{detail.saved?'★ 已收藏':'☆ 收藏'}</button>
   <button disabled={offline} onClick={()=>void onState(detail,{state:detail.state==='read'?'unseen':'read',manual:true})}>{detail.state==='read'?'标为未见':'标为已读'}</button>
   <FeedbackControls feedback={detail.feedback||[]} topicID={topicID} offline={offline} onFeedback={(action,reason,targetTopic,active)=>onFeedback(detail,action,reason,targetTopic,active)}/>
   <button disabled={offline} onClick={()=>onDeep(detail)}>深度分析</button>
   <span className="grow"/>
   <a href={detail.canonical_url} target="_blank" rel="noopener noreferrer" onClick={()=>void onState(detail,{state:'read',opened:true})}>原文 ↗</a>
  </div>
  <p className="muted">来源：{(detail.sources||[]).map(s=>{try{return new URL(s.url).hostname}catch{return s.url}}).join('、')}</p>
 </div>;
}


function CoverageSummary({coverage}:{coverage?:EditionCoverage}){
 if(!coverage)return null;
 return <div className="coverage">
  <div className="inline wrap">
   <span className="tag">来源 {coverage.succeeded_sources}/{coverage.total_sources} · {coverageLabels[coverage.sources_status]||coverage.sources_status}</span>
   <span className="tag">搜索 {coverage.search?.status==='not_applicable'?'不适用':`${coverage.search?.total??0} 次 · ${coverageLabels[coverage.search?.status||'']||coverage.search?.status}`}</span>
   <span className="tag">待分析 {coverage.analysis_pending}</span>
   {coverage.data_cutoff&&<span className="muted">数据截止 {time(coverage.data_cutoff)}</span>}
  </div>
  {coverage.failed?.length>0&&<ul className="coverage-failed">{coverage.failed.map(f=><li key={f.source_id+f.error}>{f.url} · {f.error}</li>)}</ul>}
  {coverage.note&&<p className="muted">{coverage.note}</p>}
 </div>;
}

function EditionBody({detail,topics,onOpenArticle}:{detail:EditionDetail;topics:Topic[];onOpenArticle:(id:string)=>void}){
 const version=detail.version,body=version.body||{},items=detail.items||[];
 const byKey:Record<string,EditionItem>={};items.forEach(i=>{byKey[i.citation_key]=i});
 const topicName=(id?:string|null)=>id?topics.find(t=>t.id===id)?.name||'':'';
 return <div className="edition-body">
  <div className="meta"><span className={'status '+version.status}>{editionStatusLabels[version.status]||version.status}</span><span>v{version.version}</span><span>窗口 {time(detail.edition.window_start)} – {time(detail.edition.window_end)}</span><span>生成 {time(version.created_at)}</span>{version.change_note&&<span className="tag">{version.change_note}</span>}</div>
  <CoverageSummary coverage={version.coverage}/>
  {detail.edition.kind==='brief'&&<>
   {body.summary&&<p className="summary">{body.summary}</p>}
   {body.generation_status&&<p className="muted">生成状态：{generationLabels[body.generation_status]||body.generation_status}{body.generation_error?' · '+body.generation_error:''}</p>}
   {body.generation_note&&<p className="muted">{body.generation_note}</p>}
   {(body.claims||[]).length>0?<div className="expanded-section"><h3>核心结论与引用</h3><ul>{body.claims.map((c:any,i:number)=><li key={i}>{c.text} <span className="citations">{(c.citation_keys||[]).map((k:string)=>{const item=byKey[k];return <button key={k} className="link-button" onClick={()=>item&&onOpenArticle(item.article_id)}>[{k}]{item?.title_snapshot?` ${item.title_snapshot}`:''}</button>})}</span></li>)}</ul></div>:<p className="muted">本期暂无结论</p>}
   {Number(body.rejected_claims||0)>0&&<p className="muted">已过滤 {body.rejected_claims} 条引用无效的结论</p>}
   {(body.events||[]).length>0&&<div className="expanded-section"><h3>覆盖事件</h3><ul>{body.events.map((e:any,i:number)=><li key={i}>{e.title||e.event_id} <span className="muted">（{e.article_ids?.length||0} 条）</span></li>)}</ul></div>}
  </>}
  {detail.edition.kind==='top10'&&<>
   <p className="muted">{body.note||'按事件去重与综合评分选出'}{body.weight_version?' · 权重版本 '+body.weight_version:''}</p>
   {items.length>0?<ol className="edition-items">{items.map(item=><li key={item.article_id}><span className="score">{Math.round(item.score_snapshot??0)}</span><div><button className="article-title" onClick={()=>onOpenArticle(item.article_id)}>{item.title_snapshot}</button><div className="meta"><span>{item.citation_key}</span>{item.topic_id&&<span>{topicName(item.topic_id)}</span>}{item.merged_into&&<span className="tag">已合并</span>}<a href={item.current_url||item.source_url} target="_blank" rel="noopener noreferrer">原文 ↗</a></div></div></li>)}</ol>:<p className="muted">本期没有符合条件的条目</p>}
  </>}
  {detail.edition.kind==='brief'&&items.length>0&&<div className="expanded-section"><h3>引用来源</h3><ol className="edition-items">{items.map(item=><li key={item.article_id}><span className="tag">{item.citation_key}</span><button className="link-button" onClick={()=>onOpenArticle(item.article_id)}>{item.title_snapshot}</button></li>)}</ol></div>}
 </div>;
}

function EditionDiffView({diff}:{diff?:EditionDiff}){
 if(!diff||diff.from_version==null)return null;
 const empty=!diff.added_items?.length&&!diff.removed_items?.length&&!diff.added_claims?.length&&!diff.removed_claims?.length;
 return <div className="expanded-section"><h3>与 v{diff.from_version} 的差异</h3>
  {empty&&<p className="muted">与上一版内容一致</p>}
  {diff.added_items?.length>0&&<p><strong>新增条目：</strong>{diff.added_items.map(i=>`${i.citation_key} ${i.title_snapshot}`).join('；')}</p>}
  {diff.removed_items?.length>0&&<p><strong>移除条目：</strong>{diff.removed_items.map(i=>`${i.citation_key} ${i.title_snapshot}`).join('；')}</p>}
  {diff.added_claims?.length>0&&<ul>{diff.added_claims.map((c,i)=><li key={'a'+i}>＋ {c}</li>)}</ul>}
  {diff.removed_claims?.length>0&&<ul>{diff.removed_claims.map((c,i)=><li key={'r'+i}>－ {c}</li>)}</ul>}
 </div>;
}

function EditionArchive({scope,onScope,topics,offline,onOpenArticle}:{scope:string;onScope:(s:string)=>void;topics:Topic[];offline:boolean;onOpenArticle:(id:string)=>void}){
 const [kind,setKind]=useState(''),[list,setList]=useState<Edition[]|null>(null),[selected,setSelected]=useState<EditionDetail|null>(null),[versions,setVersions]=useState<EditionVersion[]>([]),[busy,setBusy]=useState(false),[error,setError]=useState('');
 async function loadList(){setBusy(true);setError('');try{const params=new URLSearchParams({limit:'20'});if(scope)params.set('topic_id',scope);if(kind)params.set('kind',kind);const data=await api('/editions?'+params.toString());setList(data.items);setSelected(null);setVersions([])}catch(e){setError(e instanceof Error?e.message:String(e))}finally{setBusy(false)}}
 async function openEdition(id:string){setBusy(true);setError('');try{const v=await api('/editions/'+id+'/versions');setVersions(v.items);const ver=v.items?.[0]?.version||1;const detail=await api<EditionDetail>('/editions/'+id+'/versions/'+ver);setSelected(detail)}catch(e){setError(e instanceof Error?e.message:String(e))}finally{setBusy(false)}}
 async function openVersion(id:string,version:number){setBusy(true);setError('');try{const detail=await api<EditionDetail>('/editions/'+id+'/versions/'+version);setSelected(detail)}catch(e){setError(e instanceof Error?e.message:String(e))}finally{setBusy(false)}}
 useEffect(()=>{loadList()},[scope,kind]);
 return <div>
  <div className="toolbar"><select aria-label="交付范围" value={scope} onChange={e=>onScope(e.target.value)}><option value="">全局</option>{topics.map(t=><option key={t.id} value={t.id}>{t.name}</option>)}</select><select aria-label="交付类型" value={kind} onChange={e=>setKind(e.target.value)}><option value="">全部类型</option><option value="top10">Top 10</option><option value="brief">AI 简报</option></select><button disabled={busy} onClick={()=>loadList()}>刷新版次</button></div>
  {error&&<p role="alert" className="error">{error}</p>}
  {!list?<p className="muted">正在加载版次…</p>:list.length===0?<p className="muted">该范围暂无交付版次。可在上方生成，或等待每日计划执行。</p>:<div className="table-wrap"><table><thead><tr><th>窗口</th><th>类型</th><th>状态</th><th>版本</th><th>条目 / 结论</th><th>操作</th></tr></thead><tbody>{list.map(e=><tr key={e.id}><td>{time(e.window_start)} – {time(e.window_end)}<br/><small>{e.timezone}</small></td><td>{editionKindLabels[e.kind]||e.kind}</td><td><span className={'status '+e.status}>{editionStatusLabels[e.status||'']||e.status}</span></td><td>v{e.current_version}</td><td>{e.item_count} 条{e.kind==='brief'?` · ${e.claim_count} 结论`:''}<br/><small>{e.versions_count} 个版本</small></td><td><button disabled={busy} onClick={()=>openEdition(e.id)}>查看</button></td></tr>)}</tbody></table></div>}
  {selected&&<div className="panel" style={{marginTop:15}}>
   <div className="title-row"><h2>{editionKindLabels[selected.edition.kind]||selected.edition.kind} · {time(selected.edition.window_start)}</h2><button onClick={()=>{setSelected(null);setVersions([])}}>关闭</button></div>
   {versions.length>1&&<div className="inline wrap" style={{marginBottom:12}}><span className="muted">历史版本：</span>{versions.map(v=><button key={v.id} className={v.version===selected.version.version?'selected':''} disabled={busy||offline} onClick={()=>openVersion(selected.edition.id,v.version)}>v{v.version} · {editionStatusLabels[v.status]||v.status}{v.change_note?` · ${v.change_note}`:''}</button>)}</div>}
   <EditionBody detail={selected} topics={topics} onOpenArticle={onOpenArticle}/>
   <EditionDiffView diff={selected.diff}/>
  </div>}
 </div>;
}

function DiagnosticsView({diag,onClose}:{diag:any;onClose:()=>void}){
 const st=diag.step||{};
 return <div className="expanded-section diag-box">
  <div className="title-row"><h3>脱敏诊断</h3><button onClick={onClose}>关闭诊断</button></div>
  <p className="muted">来源：{diag.source?.connector||'—'} · {diag.source?.url||'—'} · 状态：{labels[st.status]||st.status} · 错误码：{st.error_code||'—'} · 生成：{time(diag.generated_at)}</p>
  <pre className="json-box" aria-label="诊断摘要">{JSON.stringify(st.diagnostics||{},null,2)}</pre>
  {diag.usage_calls?.length>0&&<div className="table-wrap"><table><thead><tr><th>任务 / 模板</th><th>Provider / 模型</th><th>状态</th><th>Token</th><th>耗时 / 费用</th></tr></thead><tbody>{diag.usage_calls.map((u:any)=><tr key={u.attempt_id}><td>{taskLabels[u.task]||u.task}<br/><small>{u.template_version}</small></td><td>{u.provider}<br/><small>{u.model}</small></td><td>{labels[u.status]||u.status}</td><td>{u.tokens?`${u.tokens.prompt_tokens??'?'} / ${u.tokens.completion_tokens??'?'}`:'未知'}</td><td>{u.latency_ms??'—'} ms<br/><small>{u.cost==null?'费用未知':Number(u.cost).toFixed(6)+' '+(u.currency||'')}</small></td></tr>)}</tbody></table></div>}
  {diag.search_queries?.length>0&&<div><h4>搜索轮次</h4>{diag.search_queries.map((q:any,i:number)=><p key={i}>第 {q.round} 轮 · {q.provider} · “{q.query}” · 命中 {q.hit_count} / 新增 {q.new_count} · {q.duration_ms??'—'} ms · {labels[q.status]||q.status}{q.error?' · '+q.error:''}</p>)}</div>}
 </div>;
}

function ProviderEditor({p,routes,tasks,busy,offline,perform,setNotice,onRefresh}:{p:any;routes:any[];tasks:string[];busy:boolean;offline:boolean;perform:(fn:()=>Promise<void>)=>Promise<void>;setNotice:(s:string)=>void;onRefresh:()=>Promise<void>}){
 const routeOf=(task:string)=>{const r=routes.find(x=>x.task===task);return r?.primary_provider===p.id?'primary':r?.fallback_provider===p.id?'fallback':''};
 const initialRoles=Object.fromEntries(tasks.map(t=>[t,routeOf(t)]));
 const [form,setForm]=useState({label:p.label||'',model:p.model||'',credential_ref:p.credential_ref||'',endpoint_ref:p.endpoint_ref||'',price_ref:p.price_ref||'',enabled:!!p.enabled});
 const [roles,setRoles]=useState<Record<string,string>>(()=>Object.fromEntries(tasks.map(t=>[t,routeOf(t)])));
 async function save(){await perform(async()=>{const routesPatch:Record<string,string>={};for(const t of tasks){if((roles[t]||'')!==(initialRoles[t]||''))routesPatch[t]=roles[t]||''}await api('/providers/'+p.id,'PUT',{...form,routes:routesPatch},p.revision);await onRefresh();setNotice('Provider 已保存，变更已记录')})}
 async function test(){await perform(async()=>{const r=await api('/providers/'+p.id+'/test','POST',{});setNotice('连接测试成功：'+r.provider+' / '+r.model)})}
 return <details className="provider-card"><summary><strong>{p.id}</strong> · {p.label||'未命名'} · {p.model} <span className="tag">{p.kind}</span><span className="tag">{p.configured?'已配置':'待配置'}</span><span className="tag">{p.enabled?'启用':'停用'}</span></summary>
  <form onSubmit={e=>{e.preventDefault();void save()}}>
   <div className="filter-grid">
    <label>显示名<input aria-label={p.id+' 显示名'} value={form.label} onChange={e=>setForm({...form,label:e.target.value})}/></label>
    <label>模型标识<input aria-label={p.id+' 模型'} value={form.model} onChange={e=>setForm({...form,model:e.target.value})}/></label>
    <label>凭证环境变量别名<input aria-label={p.id+' 凭证别名'} value={form.credential_ref} onChange={e=>setForm({...form,credential_ref:e.target.value})} placeholder="例如 DEEPSEEK_API_KEY_FILE"/></label>
    <label>地址环境变量别名<input aria-label={p.id+' 地址别名'} value={form.endpoint_ref} onChange={e=>setForm({...form,endpoint_ref:e.target.value})} placeholder="可选"/></label>
    <label>价格文件别名<input aria-label={p.id+' 价格别名'} value={form.price_ref} onChange={e=>setForm({...form,price_ref:e.target.value})} placeholder="可选"/></label>
   </div>
   <label><input type="checkbox" checked={form.enabled} onChange={e=>setForm({...form,enabled:e.target.checked})}/> 启用该 Provider</label>
   <div className="expanded-section"><h3>任务路由（本 Provider 角色）</h3><div className="route-grid">{tasks.map(t=><label key={t}>{taskLabels[t]||t}<select aria-label={p.id+' '+t+' 路由'} value={roles[t]||''} onChange={e=>setRoles({...roles,[t]:e.target.value})}><option value="">不参与</option><option value="primary">主模型</option><option value="fallback">备用模型</option></select></label>)}</div></div>
   <div className="inline wrap"><button className="primary" disabled={busy||offline}>保存 Provider</button><button type="button" disabled={busy||offline} onClick={()=>void test()}>测试连接</button><span className="muted">版本 {p.revision} · 更新 {time(p.updated_at)}</span></div>
  </form>
 </details>;
}

function ProviderPanel({providers,routes,tasks,searchProviders,busy,offline,perform,setNotice,onRefresh}:{providers:any[];routes:any[];tasks:string[];searchProviders:{id:string;configured:boolean}[];busy:boolean;offline:boolean;perform:(fn:()=>Promise<void>)=>Promise<void>;setNotice:(s:string)=>void;onRefresh:()=>Promise<void>}){
 return <>
  <p className="muted">模型服务凭证只保存环境变量别名，不保存密钥内容。每个任务可配置主模型与备用模型；主模型输出校验失败时自动尝试备用模型。</p>
  {searchProviders.length>0&&<p>搜索服务：{searchProviders.map(p=>p.id+(p.configured?'（已配置）':'（待配置）')).join('、')}</p>}
  {routes.length>0&&<div className="table-wrap"><table><thead><tr><th>任务</th><th>主模型</th><th>备用模型</th><th>版本</th></tr></thead><tbody>{routes.map((r:any)=><tr key={r.task}><td>{taskLabels[r.task]||r.task}<br/><small>{r.task}</small></td><td>{r.primary_provider||'未设置'}</td><td>{r.fallback_provider||'无'}</td><td>{r.revision}</td></tr>)}</tbody></table></div>}
  {providers.map(p=><ProviderEditor key={p.id+'-'+p.revision} p={p} routes={routes} tasks={tasks} busy={busy} offline={offline} perform={perform} setNotice={setNotice} onRefresh={onRefresh}/>)}
 </>;
}

function ConfigPanel({busy,offline,perform,setNotice,onApplied}:{busy:boolean;offline:boolean;perform:(fn:()=>Promise<void>)=>Promise<void>;setNotice:(s:string)=>void;onApplied:()=>Promise<void>}){
 const [exported,setExported]=useState('');
 const [importText,setImportText]=useState('');
 const [preview,setPreview]=useState<any>(null);
 const [allowNew,setAllowNew]=useState(false);
 async function doExport(){await perform(async()=>{const data=await api('/config/export');setExported(JSON.stringify(data,null,2));setNotice('配置已导出，不含凭证内容')})}
 async function doPreview(){await perform(async()=>{let parsed:any;try{parsed=JSON.parse(importText)}catch{throw new Error('配置内容不是有效 JSON')}const data=await api('/config/import/preview','POST',{config:parsed});setPreview(data);setAllowNew(false);setNotice('导入预览已生成，请核对后确认')})}
 async function doCommit(){if(!preview)return;await perform(async()=>{await api('/config/import/commit','POST',{preview_id:preview.preview_id,config_version:preview.config_version,confirm:true,allow_new_sources:allowNew});setPreview(null);setImportText('');setNotice('配置导入已应用并记录变更');await onApplied()})}
 return <div>
  <p className="muted">导出不包含密钥及敏感凭证；导入先预览冲突、缺失引用与新增来源，确认后才生效。数据库恢复仅在服务端执行。</p>
  <div className="inline wrap"><button disabled={busy||offline} onClick={()=>void doExport()}>导出配置</button><button disabled={busy||offline||!exported} onClick={()=>{setImportText(exported);setPreview(null)}}>将导出内容填入导入框</button></div>
  {exported&&<textarea className="json-box" aria-label="导出配置内容" readOnly value={exported} rows={8}/>}
  <label>导入配置（JSON）<textarea className="json-box" aria-label="导入配置内容" value={importText} onChange={e=>setImportText(e.target.value)} rows={8} placeholder="粘贴配置 JSON"/></label>
  <div className="inline wrap"><button className="primary" disabled={busy||offline||!importText.trim()} onClick={()=>void doPreview()}>预览导入</button>{preview&&<button disabled={busy||offline} onClick={()=>setPreview(null)}>取消预览</button>}</div>
  {preview&&<div className="preview">
   <h3>导入预览 {preview.blocking?<span className="status failed">存在阻塞项</span>:<span className="status">可提交</span>}</h3>
   {preview.blocking&&<p className="error">存在冲突或缺失引用，请修正配置后重新预览。</p>}
   {preview.conflicts?.length>0&&<div><strong>冲突</strong><ul>{preview.conflicts.map((c:any,i:number)=><li key={i}>{JSON.stringify(c)}</li>)}</ul></div>}
   {preview.missing_refs?.length>0&&<div><strong>缺失引用</strong><ul>{preview.missing_refs.map((c:any,i:number)=><li key={i}>{JSON.stringify(c)}</li>)}</ul></div>}
   {preview.changes&&Object.keys(preview.changes).length>0&&<div><strong>变更</strong><ul>{Object.entries(preview.changes).flatMap(([group,list])=>((list as any[])||[]).map((c:any,i:number)=><li key={group+i}>{group}：{JSON.stringify(c)}</li>))}</ul></div>}
   {preview.new_sources?.length>0&&<div><strong>新增外部来源</strong><ul>{preview.new_sources.map((u:string,i:number)=><li key={i}>{u}</li>)}</ul></div>}
   {preview.warnings?.length>0&&<div><strong>警告</strong><ul>{preview.warnings.map((w:string,i:number)=><li key={i}>{w}</li>)}</ul></div>}
   {preview.requires_new_sources&&<label><input type="checkbox" checked={allowNew} onChange={e=>setAllowNew(e.target.checked)}/> 允许新增外部来源</label>}
   <button className="primary" disabled={busy||offline||preview.blocking||(preview.requires_new_sources&&!allowNew)} onClick={()=>void doCommit()}>确认导入</button>
  </div>}
 </div>;
}

function App(){
 const [signed,setSigned]=useState<boolean|null>(null),[password,setPassword]=useState(''),[error,setError]=useState(''),[notice,setNotice]=useState('');
 const [page,setPage]=useState(()=>localStorage.getItem('radar.page')||'home'),[topics,setTopics]=useState<Topic[]>([]),[topic,setTopic]=useState(()=>localStorage.getItem('radar.topic')||''),[busy,setBusy]=useState(false),[menu,setMenu]=useState(false);
 const [feed,setFeed]=useState<Feed|null>(null),[state,setState]=useState(''),[sort,setSort]=useState('score_desc'),[search,setSearch]=useState(''),[query,setQuery]=useState(''),[opened,setOpened]=useState<string|null>(null);
 const [view,setView]=useState<'cards'|'list'|'reader'>(()=>(localStorage.getItem('radar.view') as any)||'cards'),[selectedArticle,setSelectedArticle]=useState<string|null>(null),[detailVersion,setDetailVersion]=useState(0);
 const [searchForm,setSearchForm]=useState<SearchForm>(emptySearch),[searchResults,setSearchResults]=useState<Feed|null>(null);
 const [runs,setRuns]=useState<any[]>([]),[sources,setSources]=useState<any[]>([]),[schedules,setSchedules]=useState<any[]>([]),[usage,setUsage]=useState<any>(null),[providers,setProviders]=useState<any[]>([]),[searchProviders,setSearchProviders]=useState<{id:string;configured:boolean}[]>([]),[filtered,setFiltered]=useState<any[]>([]),[candidates,setCandidates]=useState<any[]>([]);
 const [prefs,setPrefs]=useState<Preferences|null>(null),[prefScope,setPrefScope]=useState(''),[prefForm,setPrefForm]=useState({tags:'',types:'',depths:'',sources:''});
 const [dialog,setDialog]=useState(false),[name,setName]=useState(''),[description,setDescription]=useState(''),[interests,setInterests]=useState(''),[exclude,setExclude]=useState(''),[interval,setIntervalMinutes]=useState(120),[draftRun,setDraftRun]=useState(''),[questions,setQuestions]=useState<string[]>([]),[deepRun,setDeepRun]=useState('');
 const [searchMode,setSearchMode]=useState('off'),[allowedProviders,setAllowedProviders]=useState<string[]>([]),[searchQueries,setSearchQueries]=useState('');
 const [sourceURL,setSourceURL]=useState(''),[sourceConnector,setSourceConnector]=useState('rss'),[sourceRules,setSourceRules]=useState(''),[preview,setPreview]=useState<any>(null),[target,setTarget]=useState(''),[days,setDays]=useState(7),[fresh,setFresh]=useState(false),[selectedRun,setSelectedRun]=useState<any>(null);
 const [home,setHome]=useState<Home|null>(null),[homeArticle,setHomeArticle]=useState<string|null>(null),[editionScope,setEditionScope]=useState('');
 const [offline,setOffline]=useState(!navigator.onLine),[dark,setDark]=useState(()=>localStorage.getItem('radar.theme')==='dark');
 const [session,setSession]=useState<{developer_mode:boolean;developer_until?:string|null}>({developer_mode:false});
 const [runFilter,setRunFilter]=useState({kind:'',topic_id:'',from:'',to:''});
 const runFilterRef=useRef(runFilter);runFilterRef.current=runFilter;
 const [changes,setChanges]=useState<any[]>([]),[diag,setDiag]=useState<any>(null),[diagStep,setDiagStep]=useState('');
 const [devOpen,setDevOpen]=useState(false),[devPassword,setDevPassword]=useState(''),[replayStepID,setReplayStepID]=useState('');
 const [providerRoutes,setProviderRoutes]=useState<any[]>([]),[modelTasks,setModelTasks]=useState<string[]>([]);
 const [usageFilter,setUsageFilter]=useState({provider:'',task:'',timezone:'Asia/Shanghai',from:'',to:''});
 const dialogRef=useRef<HTMLDialogElement>(null),feedGeneration=useRef(0),stateWrites=useRef(new Set<string>()),feedRef=useRef(feed),searchRef=useRef(searchResults),draftApplied=useRef(''),trigger=useRef<HTMLButtonElement>(null),lastRunSignature=useRef('');
 feedRef.current=feed;searchRef.current=searchResults;
 const report=(e:unknown)=>setError(e instanceof Error?e.message:String(e));
 async function perform(fn:()=>Promise<void>){setError('');setBusy(true);try{await fn()}catch(e){report(e)}finally{setBusy(false)}}
 async function refreshTopics(){const data=await api('/topics');setTopics(data.items)}
 const runsQuery=()=>{const f=runFilterRef.current;const p=new URLSearchParams();if(f.kind)p.set('kind',f.kind);if(f.topic_id)p.set('topic_id',f.topic_id);if(f.from)p.set('from',new Date(f.from).toISOString());if(f.to)p.set('to',new Date(f.to).toISOString());const q=p.toString();return q?'?'+q:''};
 const usageQuery=()=>{const f=usageFilter;const p=new URLSearchParams();if(f.provider)p.set('provider',f.provider);if(f.task)p.set('task',f.task);if(f.timezone)p.set('timezone',f.timezone);if(f.from)p.set('from',new Date(f.from).toISOString());if(f.to)p.set('to',new Date(f.to).toISOString());const q=p.toString();return q?'?'+q:''};
 async function refreshProviders(){const d=await api('/providers');setProviders(d.items);setSearchProviders(d.search_providers||[]);setProviderRoutes(d.routes||[]);setModelTasks(d.tasks||[])}
 async function loadRuns(){const d=await api('/runs'+runsQuery());setRuns(d.items)}
 async function loadChanges(){const d=await api('/changes?limit=50');setChanges(d.items)}
 async function loadUsage(){setUsage(await api('/usage'+usageQuery()))}
 async function refreshManagement(){const [r,s,c,f,cand,ch]=await Promise.all([api('/runs'+runsQuery()),api('/sources'),api('/schedules'),api('/filtered'),api('/source-candidates'),api('/changes?limit=50')]);setRuns(r.items);setSources(s.items);setSchedules(c.items);setFiltered(f.items);setCandidates(cand.items);setChanges(ch.items)}
 async function enableDeveloper(){await perform(async()=>{await api('/developer/session','POST',{password:devPassword});const d=await api('/session');setSession({developer_mode:!!d.developer_mode,developer_until:d.developer_until});setDevPassword('');setDevOpen(false);setNotice('开发者模式已开启，15 分钟内有效')})}
 async function disableDeveloper(){await perform(async()=>{await api('/developer/session','DELETE');setSession({developer_mode:false,developer_until:null});setDiag(null);setDiagStep('');setNotice('开发者模式已关闭')})}
 async function loadDiagnostics(stepID:string){await perform(async()=>{setDiagStep(stepID);setDiag(await api('/steps/'+stepID+'/diagnostics'))})}
 async function replayStep(stepID:string){await perform(async()=>{const r=await api('/steps/'+stepID+'/replay','POST',{confirm:true});setReplayStepID('');setNotice('单步重跑任务已加入队列，可能产生模型调用费用');await refreshManagement();if(r.run_id)setSelectedRun(await api('/runs/'+r.run_id))})}
 async function rollbackChange(id:string){await perform(async()=>{await api('/changes/'+id+'/rollback','POST',{});await refreshManagement();await refreshTopics();await refreshProviders();setNotice('变更已回滚，并记录为新的变更版本')})}
 async function providerChanged(){await Promise.all([refreshProviders(),loadChanges()])}
 async function configApplied(){await refreshTopics();await refreshManagement();await refreshProviders()}
 const feedParams=()=>new URLSearchParams({limit:'20',sort,...(topic?{topic_id:topic}:{}),...(state?{state}:{}),...(page==='saved'?{saved:'true'}:{}),...(query?{q:query}:{})});
 async function loadHome(){const data=await api<Home>('/home');setHome(data)}
 async function generateEdition(scope:string,kind:'top10'|'brief'){await perform(async()=>{await api('/runs','POST',{kind,...(scope?{topic_id:scope}:{})});setNotice((kind==='top10'?'Top 10':'简报')+'任务已加入队列，完成后点击刷新')})}
 async function loadFeed(more=false){const generation=++feedGeneration.current;const params=feedParams();if(more&&feed?.next_cursor)params.set('cursor',feed.next_cursor);const data=await api<Feed>('/feed?'+params.toString());if(generation!==feedGeneration.current)return;setFeed(prev=>more&&prev?{...data,items:[...prev.items,...data.items]}:data);setFresh(false)}
 async function loadSearch(form:SearchForm=searchForm,more=false){const params=new URLSearchParams({limit:'20',sort:form.sort||'score_desc'});for(const key of ['q','topic_id','label','author','source_id','state','saved','liked','disliked','origin','min_score','max_score'] as const){const v=form[key];if(v)params.set(key,v)}if(form.from)params.set('from',new Date(form.from).toISOString());if(form.to)params.set('to',new Date(form.to).toISOString());if(more&&searchResults?.next_cursor)params.set('cursor',searchResults.next_cursor);const data=await api<Feed>('/search?'+params.toString());setSearchResults(prev=>more&&prev?{...data,items:[...prev.items,...data.items]}:data)}
 function applyPrefs(data:Preferences){setPrefs(data);setPrefForm({tags:prefLines(data.explicit?.values.tags),types:prefLines(data.explicit?.values.types),depths:prefLines(data.explicit?.values.depths),sources:prefLines(data.explicit?.values.sources)})}
 async function loadPreferences(scope=prefScope){const data=await api<Preferences>('/preferences'+(scope?'?topic_id='+scope:''));applyPrefs(data)}
 const setSearchField=(key:keyof SearchForm,value:string)=>setSearchForm(prev=>({...prev,[key]:value}));
 useEffect(()=>{api('/session').then(d=>{setSession({developer_mode:!!d.developer_mode,developer_until:d.developer_until});setSigned(true)}).catch(()=>setSigned(false));const unauth=()=>setSigned(false);const on=()=>{setOffline(false);setFresh(true)},off=()=>setOffline(true);window.addEventListener('radar:unauthorized',unauth);window.addEventListener('online',on);window.addEventListener('offline',off);return()=>{window.removeEventListener('radar:unauthorized',unauth);window.removeEventListener('online',on);window.removeEventListener('offline',off)}},[]);
 useEffect(()=>{document.documentElement.dataset.theme=dark?'dark':'light';localStorage.setItem('radar.theme',dark?'dark':'light')},[dark]);
 useEffect(()=>{localStorage.setItem('radar.view',view)},[view]);
 useEffect(()=>{if(!signed)return;refreshTopics().catch(report);refreshManagement().catch(report);refreshProviders().catch(report);const timer=window.setInterval(()=>{if(document.hidden||!navigator.onLine)return;api('/runs'+runsQuery()).then(d=>{setRuns(d.items);const sig=JSON.stringify(d.items.map((r:any)=>[r.id,r.status,r.finished_at]));if(lastRunSignature.current&&sig!==lastRunSignature.current)setFresh(true);lastRunSignature.current=sig}).catch(report)},5000);return()=>clearInterval(timer)},[signed]);
 useEffect(()=>{if(!signed)return;const es=new EventSource('/api/v1/events');const refresh=()=>{setFresh(true);api('/runs'+runsQuery()).then(d=>setRuns(d.items)).catch(()=>{})};for(const name of ['run.updated','feed.ready','edition.published'])es.addEventListener(name,refresh);return()=>es.close()},[signed]);
 useEffect(()=>{if(signed&&page==='activity')loadRuns().catch(report)},[signed,page,runFilter]);
 useEffect(()=>{if(!signed)return;if(page==='home'){loadHome().catch(report)}else if(page==='feed'||page==='saved'){setFeed(null);loadFeed().catch(report)}else if(page==='usage'){loadUsage().catch(report)}else if(page==='search'){setSearchResults(null);loadSearch(searchForm).catch(report)}else if(page==='preferences'){setPrefs(null);loadPreferences(prefScope).catch(report)}else{refreshManagement().catch(report)}return()=>{feedGeneration.current++}},[signed,page,topic,state,sort,query,prefScope]);
 useEffect(()=>{if(view==='reader'&&feed?.items.length&&(!selectedArticle||!feed.items.some(a=>a.article_id===selectedArticle)))setSelectedArticle(feed.items[0].article_id)},[view,feed,selectedArticle]);
 useEffect(()=>{if(dialog){dialogRef.current?.showModal()}else{dialogRef.current?.close();trigger.current?.focus()}},[dialog]);
 useEffect(()=>{if(!draftRun)return;const poll=async()=>{try{const r=await api('/runs/'+draftRun);if(r.status==='succeeded'&&draftApplied.current!==r.id){draftApplied.current=r.id;setInterests(r.result.interests.join('\n'));setExclude(r.result.exclude.join('\n'));setQuestions(r.result.questions);setDraftRun('');setNotice('AI 草稿已生成，请审查并确认后创建主题')}else if(r.status==='failed'){setDraftRun('');setError(r.error||'草稿生成失败')}}catch(e){report(e)}};poll();const timer=window.setInterval(poll,2000);return()=>clearInterval(timer)},[draftRun]);
 useEffect(()=>{if(!deepRun)return;const poll=async()=>{try{const r=await api('/runs/'+deepRun);if(r.status==='succeeded'){setDeepRun('');setNotice('深度分析已完成');setDetailVersion(v=>v+1)}else if(r.status==='failed'||r.status==='partial'){setDeepRun('');setError(r.error||'深度分析失败');setDetailVersion(v=>v+1)}}catch(e){setDeepRun('');report(e)}};poll();const timer=window.setInterval(poll,2000);return()=>clearInterval(timer)},[deepRun]);
 function applyCardUpdate(id:string,patch:object){const update=(prev:Feed|null)=>prev?{...prev,items:prev.items.map(a=>a.article_id===id?{...a,...patch}:a)}:prev;setFeed(update);setSearchResults(update)}
 async function changeState(card:Card,patch:object){
  if(offline)return;
  const manual=Object.hasOwn(patch,'saved')||Object.hasOwn(patch,'manual')||(patch as any).state==='read'||(patch as any).opened;
  if(stateWrites.current.has(card.article_id)&&!manual)return;
  stateWrites.current.add(card.article_id);
  try{
   let current=feedRef.current?.items.find(a=>a.article_id===card.article_id)||searchRef.current?.items.find(a=>a.article_id===card.article_id)||card;
   for(let attempt=0;attempt<2;attempt++){
    try{
     const updated=await api('/articles/'+card.article_id+'/state','PATCH',patch,current.revision);
     applyCardUpdate(card.article_id,updated);return updated;
    }catch(e){
     if(e instanceof APIError&&e.status===412){
      const updated=await api('/articles/'+card.article_id);current={...current,...updated};applyCardUpdate(card.article_id,updated);
      if(!manual)return;
      if(attempt===1)throw new Error('状态刚刚发生变化，请重试此操作');
     }else throw e;
    }
   }
  }catch(e){report(e)}finally{stateWrites.current.delete(card.article_id)}
 }
 async function submitFeedback(card:Card,action:'like'|'dislike'|'revoke',reason:string,topicID:string,active?:Feedback){
  if(offline)return;
  try{
   let result:any;
   if(action==='revoke'){if(!active)return;result=await api('/feedback/'+active.id+'/revoke','POST',{})}
   else result=await api('/feedback','POST',{article_id:card.article_id,action,reason,...(topicID?{topic_id:topicID}:{})});
   const scope=result.scope;
   const list=(card.feedback||[]).filter(f=>f.id!==result.revoked_id&&f.scope!==scope);
   if(result.action!=='revoke')list.push({id:result.id,scope:result.scope,action:result.action,reason:result.reason});
   applyCardUpdate(card.article_id,{feedback:list});
   setDetailVersion(v=>v+1);
   if(page==='feed'||page==='saved')await loadFeed();else if(page==='search')await loadSearch(searchForm);
  }catch(e){report(e)}
 }
 async function requestDeep(card:Card){
  if(offline)return;
  try{const targetTopic=topic||card.score_topic_id||card.topics?.[0]?.id||'';const r=await api('/articles/'+card.article_id+'/analysis','POST',targetTopic?{topic_id:targetTopic}:{});setNotice('深度分析任务已加入队列');setDeepRun(r.run_id)}catch(e){report(e)}
 }
 useEffect(()=>{if(!feed)return;const timers=new Map<Element,number>();const clear=()=>{timers.forEach(clearTimeout);timers.clear()};const observer=new IntersectionObserver(entries=>entries.forEach(e=>{const t=timers.get(e.target);if(t)clearTimeout(t);timers.delete(e.target);if(e.intersectionRatio>=.5&&!document.hidden){timers.set(e.target,window.setTimeout(()=>{const card=feedRef.current?.items.find(a=>a.article_id===(e.target as HTMLElement).dataset.article);if(!document.hidden&&e.target.isConnected&&card?.state==='unseen')void changeState(card,{state:'seen'})},1000))}}),{threshold:.5});document.querySelectorAll('[data-article]').forEach(el=>observer.observe(el));const visibility=()=>{clear();observer.disconnect();if(!document.hidden)document.querySelectorAll('[data-article]').forEach(el=>observer.observe(el))};document.addEventListener('visibilitychange',visibility);return()=>{clear();observer.disconnect();document.removeEventListener('visibilitychange',visibility)}},[feed,offline]);
 function navigate(p:string,id=''){setPage(p);setTopic(id);localStorage.setItem('radar.page',p);localStorage.setItem('radar.topic',id);setOpened(null);setSelectedArticle(null);setHomeArticle(null);setMenu(false);setError('')}
 async function login(e:React.FormEvent){e.preventDefault();await perform(async()=>{await api('/session','POST',{password});setPassword('');setSigned(true)})}
 const selected=topics.find(t=>t.id===topic);
 const pageTitle=page==='feed'?(selected?.name||'全部信息'):({home:'今日雷达',saved:'我的收藏',search:'搜索',sources:'信息源',activity:'运行中心',usage:'模型用量',preferences:'兴趣偏好',settings:'主题与设置'} as Record<string,string>)[page];
 const renderCard=(card:Card,trackSeen=false)=><ArticleCard key={card.article_id} card={card} opened={view==='reader'?null:opened} onToggle={id=>{if(view==='reader'){setSelectedArticle(id)}else setOpened(opened===id?null:id)}} onState={changeState} onFeedback={submitFeedback} onDeep={requestDeep} offline={offline} trackSeen={trackSeen} defaultTopicID={topic||card.score_topic_id||card.topics[0]?.id||''} detailVersion={detailVersion} readerMode={view==='reader'}/>;
 const renderFeed=(data:Feed|null,trackSeen=false)=>{if(!data)return <div className="panel empty">正在加载文章…</div>;if(data.items.length===0)return null;if(view==='reader')return <div className="reader-layout"><div className="reader-list">{data.items.map(c=>renderCard(c,trackSeen))}</div><ArticleReader id={selectedArticle} offline={offline} detailVersion={detailVersion} onState={changeState} onFeedback={submitFeedback} onDeep={requestDeep} onSelect={id=>{setSelectedArticle(id);setDetailVersion(v=>v+1)}}/></div>;return <div className={'feed '+(view==='list'?'list':'cards')}>{data.items.map(c=>renderCard(c,trackSeen))}</div>};
 async function saveExplicit(){await perform(async()=>{const values={tags:parsePrefLines(prefForm.tags),types:parsePrefLines(prefForm.types),depths:parsePrefLines(prefForm.depths),sources:parsePrefLines(prefForm.sources)};const data=await api<Preferences>('/preferences','PATCH',{...(prefScope?{topic_id:prefScope}:{}),values},prefs?.explicit?.version||0);applyPrefs(data);setNotice('显式偏好已保存，排序已重算')})}
 async function rebuildPrefs(){await perform(async()=>{const data=await api<Preferences>('/preferences/rebuild','POST',{topic_id:prefScope});applyPrefs(data);setNotice('学习画像已重算')})}
 async function resetPrefs(kind:'explicit'|'learned'){await perform(async()=>{const data=await api<Preferences>('/preferences/reset','POST',{topic_id:prefScope,kind});applyPrefs(data);setNotice(kind==='explicit'?'显式偏好层已重置':'学习画像层已重置')})}
 async function rollbackPrefs(kind:'explicit'|'learned',version:number){await perform(async()=>{const data=await api<Preferences>('/preferences/rollback','POST',{topic_id:prefScope,kind,version});applyPrefs(data);setNotice('已回滚到历史画像版本')})}
 if(signed===null)return <div className="loading">正在连接信息雷达…</div>;
 if(!signed)return <main className="login"><div className="login-intro"><div className="brand"><img className="brand-icon" src="/icon.jpg" alt=""/>Info Radar</div><h1>让重要信息<br/>进入你的视野。</h1><p>围绕长期关注的主题，持续采集、整理和阅读。</p></div><form onSubmit={login} className="panel login-form"><span className="eyebrow">PERSONAL WORKSPACE</span><h2>登录信息雷达</h2><label>管理员口令<input aria-label="管理员口令" type="password" autoComplete="current-password" required value={password} onChange={e=>setPassword(e.target.value)}/></label>{error&&<p role="alert" className="error">{error}</p>}<button className="primary" disabled={busy||offline}>{busy?'正在登录…':'进入工作区 →'}</button><p className="muted">账号由服务器本地初始化，数据保存在你的服务器。</p></form></main>;
 return <div className="workspace"><aside className={menu?'open':''}><div className="brand"><img className="brand-icon" src="/icon.jpg" alt=""/>Info Radar</div><span className="eyebrow">阅读工作区</span><button className={page==='home'?'nav active':'nav'} onClick={()=>navigate('home')}>◎ 今日雷达</button><button className={page==='feed'&&!topic?'nav active':'nav'} onClick={()=>navigate('feed')}>▤ 全部信息</button><button className={page==='saved'?'nav active':'nav'} onClick={()=>navigate('saved')}>☆ 我的收藏</button><button className={page==='search'?'nav active':'nav'} onClick={()=>navigate('search')}>⌕ 搜索</button><div className="section-label">关注主题</div>{topics.map(t=><button key={t.id} className={topic===t.id?'nav active':'nav'} onClick={()=>navigate('feed',t.id)}><span className={'dot '+(!t.enabled?'paused':'')}/>{t.name}{!t.enabled&&<small>暂停</small>}</button>)}<button ref={trigger} className="nav add" onClick={()=>{setName('');setDescription('');setInterests('');setExclude('');setQuestions([]);setSearchMode('off');setAllowedProviders([]);setSearchQueries('');setDialog(true)}}>＋ 新建主题</button><div className="section-label">管理</div>{[['sources','◔ 信息源'],['activity','⌁ 运行中心'],['usage','▥ 模型用量'],['preferences','◈ 兴趣偏好'],['settings','⚙ 主题与设置']].map(([p,n])=><button key={p} className={page===p?'nav active':'nav'} onClick={()=>navigate(p)}>{n}</button>)}<div className="sidebar-footer"><span className="dot"/>服务器持续采集<button onClick={()=>setDark(!dark)} aria-label="切换明暗">{dark?'☀':'☾'}</button></div></aside>
 <main><header><button className="mobile" onClick={()=>setMenu(!menu)} aria-label="展开导航">☰</button><span className="breadcrumb">工作区 / {pageTitle}</span><span className="grow"/><button onClick={()=>perform(async()=>{await api('/session','DELETE');setSigned(false);setSession({developer_mode:false});setDiag(null);setChanges([])})}>退出</button></header><section className="content"><div className="title-row"><div><span className="eyebrow">YOUR INFORMATION RADAR</span><h1>{pageTitle}</h1></div><span className="muted">{new Date().toLocaleDateString('zh-CN')}</span></div>
 {offline&&<div role="alert" className="error">网络已断开，显示的数据可能过期，操作暂不可用。</div>}{error&&<div role="alert" className="error">{error}<button onClick={()=>setError('')}>关闭</button></div>}{notice&&<div role="status" className="notice">{notice}<button onClick={()=>setNotice('')}>关闭</button></div>}

 {page==='home'&&<>
 <div className="panel"><div className="title-row"><div><h2>今日概览</h2><p className="muted">{home?`${time(home.today.start)} – ${time(home.today.end)} · ${home.today.timezone}`:'正在加载今日雷达…'}</p></div><button disabled={busy||offline} onClick={()=>perform(loadHome)}>刷新</button></div>
 {home&&<><div className="home-stats"><div><strong>{home.today.new_articles}</strong><span>今日新增</span></div><div><strong>{home.today.unseen_articles}</strong><span>未见文章</span></div><div><strong>{home.today.topics}</strong><span>关注主题</span></div><div><strong>{home.coverage.analysis_pending}</strong><span>待分析</span></div></div><CoverageSummary coverage={home.coverage}/><div className="inline wrap"><button className="primary" disabled={busy||offline} onClick={()=>generateEdition('','top10')}>生成全局 Top 10</button><button disabled={busy||offline} onClick={()=>generateEdition('','brief')}>生成全局简报</button></div></>}
 </div>
 {fresh&&<button className="notice full" onClick={()=>perform(loadHome)}>任务状态已更新，点击刷新首页</button>}
 {home&&<div className="home-deliveries">
  <div className="panel"><div className="title-row"><h2>全局 Top 10</h2><span className="muted">{home.top10?`v${home.top10.version.version}`:'未生成'}</span></div>{home.top10?<><EditionBody detail={home.top10} topics={topics} onOpenArticle={setHomeArticle}/><EditionDiffView diff={home.top10.diff}/></>:<p className="muted">尚未生成全局 Top 10，点击上方按钮立即生成，或等待每日计划。</p>}</div>
  <div className="panel"><div className="title-row"><h2>全局简报</h2><span className="muted">{home.brief?`v${home.brief.version.version}`:'未生成'}</span></div>{home.brief?<><EditionBody detail={home.brief} topics={topics} onOpenArticle={setHomeArticle}/><EditionDiffView diff={home.brief.diff}/></>:<p className="muted">尚未生成全局简报，点击上方按钮立即生成，或等待每日计划。</p>}</div>
 </div>}
 {home&&<div className="panel"><div className="title-row"><h2>主题概览</h2><button disabled={busy||offline} onClick={()=>perform(loadHome)}>刷新</button></div>{home.topics.length===0?<p className="muted">暂无主题，请先创建关注主题。</p>:<div className="table-wrap"><table><thead><tr><th>主题</th><th>今日新增 / 未见</th><th>待分析 / 已过滤</th><th>覆盖</th><th>操作</th></tr></thead><tbody>{home.topics.map(t=><tr key={t.id}><td>{t.name}<br/><small>{t.enabled?'启用':'暂停'}</small></td><td>{t.today_new} / {t.unseen}</td><td>{t.pending_count} / {t.filtered_count}</td><td>{coverageLabels[t.coverage.sources_status]||t.coverage.sources_status} · {t.coverage.succeeded_sources}/{t.coverage.total_sources}</td><td><button onClick={()=>navigate('feed',t.id)}>查看 Feed</button><button disabled={busy||offline||!t.enabled} onClick={()=>generateEdition(t.id,'top10')}>生成 Top 10</button><button disabled={busy||offline||!t.enabled} onClick={()=>generateEdition(t.id,'brief')}>生成简报</button><button onClick={()=>setEditionScope(t.id)}>交付历史</button></td></tr>)}</tbody></table></div>}</div>}
 {homeArticle&&<><div className="title-row"><h2>文章详情</h2><button onClick={()=>setHomeArticle(null)}>关闭</button></div><ArticleReader id={homeArticle} offline={offline} detailVersion={detailVersion} onState={async(card,patch)=>{const updated=await changeState(card,patch);if(updated)setDetailVersion(v=>v+1)}} onFeedback={submitFeedback} onDeep={requestDeep} onSelect={setHomeArticle}/></>}
 <div className="panel"><div className="title-row"><h2>版次与版本历史</h2><span className="muted">选择范围查看 Top 10 / 简报的期次、补版与差异</span></div><EditionArchive scope={editionScope} onScope={setEditionScope} topics={topics} offline={offline} onOpenArticle={setHomeArticle}/></div>
 </>}

 {(page==='feed'||page==='saved')&&<><div className="toolbar"><select aria-label="阅读状态" value={state} onChange={e=>setState(e.target.value)}><option value="">全部状态</option><option value="unseen">未见</option><option value="seen">已浏览</option><option value="read">已读</option></select><select aria-label="排序" value={sort} onChange={e=>setSort(e.target.value)}><option value="score_desc">评分优先</option><option value="time_desc">最近可读</option></select><select aria-label="视图" value={view} onChange={e=>setView(e.target.value as 'cards'|'list'|'reader')}><option value="cards">双栏卡片</option><option value="list">高密度列表</option><option value="reader">三栏阅读器</option></select><form onSubmit={e=>{e.preventDefault();setQuery(search)}} className="search"><input aria-label="搜索文章" placeholder="搜索标题和摘要" value={search} onChange={e=>setSearch(e.target.value)}/><button>搜索</button></form><button disabled={busy||offline} onClick={()=>perform(()=>loadFeed())}>刷新</button></div>{fresh&&<button className="notice full" onClick={()=>perform(()=>loadFeed())}>任务状态已更新，点击刷新内容</button>}
 {feed&&<div className="feed-meta"><span>{feed.total} 篇 · {feed.pending_count} 篇待分析 · {feed.filtered_count} 篇已过滤</span><span>快照 {time(feed.as_of)}</span></div>}
 {!feed?<div className="panel empty">正在加载文章…</div>:feed.items.length===0?<div className="panel empty"><div className="empty-icon">◎</div><h2>{feed.pending_count?'内容正在等待分析':'这里还没有可读内容'}</h2><p>{feed.pending_count?'请到运行中心查看分析进度或失败原因。':'创建主题、试采并订阅信息源后，服务器会自动整理信息。'}</p><button className="primary" onClick={()=>navigate(feed.pending_count?'activity':'sources')}>{feed.pending_count?'查看运行中心':'添加信息源'}</button></div>:renderFeed(feed,true)}{feed?.next_cursor&&<button className="full" onClick={()=>perform(()=>loadFeed(true))} disabled={busy}>加载更多</button>}</>}

 {page==='search'&&<><div className="panel"><h2>历史搜索与组合过滤</h2><p className="muted">检索双语标题、摘要、分析、标签、作者、来源与事件；可组合时间、主题、评分、阅读状态与反馈条件。</p><form onSubmit={e=>{e.preventDefault();perform(()=>loadSearch(searchForm))}}><div className="filter-grid">
 <label>关键词<input aria-label="搜索关键词" value={searchForm.q} onChange={e=>setSearchField('q',e.target.value)} placeholder="标题、摘要、标签或作者"/></label>
 <label>主题<select aria-label="搜索主题" value={searchForm.topic_id} onChange={e=>setSearchField('topic_id',e.target.value)}><option value="">全部主题</option>{topics.map(t=><option key={t.id} value={t.id}>{t.name}</option>)}</select></label>
 <label>标签<input aria-label="搜索标签" value={searchForm.label} onChange={e=>setSearchField('label',e.target.value)} placeholder="例如 Paper"/></label>
 <label>作者<input aria-label="搜索作者" value={searchForm.author} onChange={e=>setSearchField('author',e.target.value)}/></label>
 <label>来源<select aria-label="搜索来源" value={searchForm.source_id} onChange={e=>setSearchField('source_id',e.target.value)}><option value="">全部来源</option>{sources.map(s=><option key={s.id} value={s.source_id}>{s.url}</option>)}</select></label>
 <label>阅读状态<select aria-label="搜索阅读状态" value={searchForm.state} onChange={e=>setSearchField('state',e.target.value)}><option value="">全部</option><option value="unseen">未见</option><option value="seen">已浏览</option><option value="read">已读</option></select></label>
 <label>收藏<select aria-label="搜索收藏" value={searchForm.saved} onChange={e=>setSearchField('saved',e.target.value)}><option value="">全部</option><option value="true">已收藏</option><option value="false">未收藏</option></select></label>
 <label>点赞<select aria-label="搜索点赞" value={searchForm.liked} onChange={e=>setSearchField('liked',e.target.value)}><option value="">全部</option><option value="true">已赞</option><option value="false">未赞</option></select></label>
 <label>点踩<select aria-label="搜索点踩" value={searchForm.disliked} onChange={e=>setSearchField('disliked',e.target.value)}><option value="">全部</option><option value="true">已踩</option><option value="false">未踩</option></select></label>
 <label>来源标记<select aria-label="搜索来源标记" value={searchForm.origin} onChange={e=>setSearchField('origin',e.target.value)}><option value="">全部</option><option value="subscription">订阅</option><option value="search">搜索</option><option value="backfill">回溯</option></select></label>
 <label>起始时间<input aria-label="搜索起始时间" type="datetime-local" value={searchForm.from} onChange={e=>setSearchField('from',e.target.value)}/></label>
 <label>结束时间<input aria-label="搜索结束时间" type="datetime-local" value={searchForm.to} onChange={e=>setSearchField('to',e.target.value)}/></label>
 <label>最低分<input aria-label="最低分" type="number" min="0" max="100" value={searchForm.min_score} onChange={e=>setSearchField('min_score',e.target.value)}/></label>
 <label>最高分<input aria-label="最高分" type="number" min="0" max="100" value={searchForm.max_score} onChange={e=>setSearchField('max_score',e.target.value)}/></label>
 <label>排序<select aria-label="搜索排序" value={searchForm.sort} onChange={e=>setSearchField('sort',e.target.value)}><option value="score_desc">评分优先</option><option value="time_desc">最近可读</option></select></label>
 </div><div className="inline" style={{marginTop:12}}><button className="primary" disabled={busy||offline}>搜索</button><button type="button" onClick={()=>{const empty={...emptySearch};setSearchForm(empty);perform(()=>loadSearch(empty))}} disabled={busy||offline}>清空条件</button></div></form></div>
 {searchResults&&<div className="feed-meta"><span>{searchResults.total} 条结果</span><span>快照 {time(searchResults.as_of)}</span></div>}
 {!searchResults?<div className="panel empty">正在检索…</div>:searchResults.items.length===0?<div className="panel empty"><div className="empty-icon">⌕</div><h2>没有匹配的内容</h2><p>尝试放宽关键词、标签或时间范围。</p></div>:<div className="feed cards">{searchResults.items.map(c=>renderCard(c))}</div>}{searchResults?.next_cursor&&<button className="full" onClick={()=>perform(()=>loadSearch(searchForm,true))} disabled={busy}>加载更多</button>}</>}

 {page==='preferences'&&<><div className="panel"><h2>兴趣画像</h2><p className="muted">点赞、点踩、收藏、深度分析与打开原文会更新学习画像；显式偏好优先于学习画像，重置只影响选定层，排序重算无需重采。</p>
 <label>画像范围<select aria-label="画像范围" value={prefScope} onChange={e=>setPrefScope(e.target.value)}><option value="">全局</option>{topics.map(t=><option key={t.id} value={t.id}>{t.name}</option>)}</select></label>
 {prefs&&<div className="pref-grid"><div><h3>当前生效</h3><p className="muted">生效层：{Object.entries(prefs.layers).length?Object.entries(prefs.layers).map(([g,l])=>`${groupLabels[g]||g} ${l}`).join(' · '):'默认（暂无证据）'}</p>{Object.entries(groupLabels).map(([g,n])=>{const vals=prefs.effective[g]||{};return <p key={g}><strong>{n}：</strong>{Object.keys(vals).length?Object.entries(vals).map(([k,v])=>`${k} ${Math.round(v)}`).join('、'):'暂无证据'}</p>})}</div>
 <div><h3>学习画像 {prefs.learned?`v${prefs.learned.version}`:'暂无'}</h3><p className="muted">证据 {prefs.learned?.evidence_refs?.length||0} 条 · 输入截止 {time(prefs.learned?.input_cutoff)}</p><p>{prefSummary(prefs.learned?.values)}</p><p className="muted">学习层重置时间：{time(prefs.reset_at?.learned)}</p></div></div>}
 <h3>编辑显式偏好</h3><p className="muted">每行一项，格式 key=0–100。留空表示该分组不设置显式值。</p>
 <div className="filter-grid"><label>标签偏好<textarea aria-label="标签偏好" value={prefForm.tags} onChange={e=>setPrefForm(prev=>({...prev,tags:e.target.value}))} placeholder="paper=80"/></label><label>类型偏好<textarea aria-label="类型偏好" value={prefForm.types} onChange={e=>setPrefForm(prev=>({...prev,types:e.target.value}))} placeholder="paper=75"/></label><label>深度偏好<textarea aria-label="深度偏好" value={prefForm.depths} onChange={e=>setPrefForm(prev=>({...prev,depths:e.target.value}))} placeholder="deep=80"/></label><label>来源偏好<textarea aria-label="来源偏好" value={prefForm.sources} onChange={e=>setPrefForm(prev=>({...prev,sources:e.target.value}))} placeholder="来源ID=70"/></label></div>
 <div className="inline wrap"><button className="primary" disabled={busy||offline} onClick={()=>perform(saveExplicit)}>保存显式偏好</button><button disabled={busy||offline} onClick={()=>perform(rebuildPrefs)}>重建学习画像</button><button disabled={busy||offline} onClick={()=>perform(()=>resetPrefs('explicit'))}>重置显式层</button><button disabled={busy||offline} onClick={()=>perform(()=>resetPrefs('learned'))}>重置学习层</button></div></div>
 <div className="panel"><h2>画像版本历史</h2>{!prefs?.history?.length?<p className="muted">暂无版本记录</p>:<div className="table-wrap"><table><thead><tr><th>层 / 版本</th><th>时间</th><th>状态</th><th>内容</th><th>操作</th></tr></thead><tbody>{prefs.history.map(v=><tr key={v.id}><td>{v.kind==='explicit'?'显式':'学习'} v{v.version}</td><td>{time(v.created_at)}</td><td>{v.active?'生效中':'历史'}</td><td>{prefSummary(v.values)}</td><td><button disabled={busy||offline||v.active} onClick={()=>perform(()=>rollbackPrefs(v.kind,v.version))}>回滚</button></td></tr>)}</tbody></table></div>}</div></>}

 {page==='sources'&&<><div className="panel"><h2>添加 RSS / Atom 来源</h2><p className="muted">支持 RSS/Atom、静态网页声明式规则、arXiv、学术目录、GitHub 与 Hacker News。先试采确认，再订阅到主题。</p><form onSubmit={e=>{e.preventDefault();perform(async()=>{let rules:any;if(sourceConnector==='web'&&sourceRules.trim()){try{rules=JSON.parse(sourceRules)}catch{throw new Error('声明式规则不是有效 JSON')}}const p=await api('/sources/preview','POST',{url:sourceURL,connector:sourceConnector,...(rules?{rules}:{})});setPreview(p);if(p.rules)setSourceRules(JSON.stringify(p.rules,null,2))})}}>
 <label>来源类型<select aria-label="来源类型" value={sourceConnector} onChange={e=>{setSourceConnector(e.target.value);setPreview(null);if(e.target.value!=='web')setSourceRules('')}}>{connectors.map(([v,n])=><option key={v} value={v}>{n}</option>)}</select></label>
 <label>RSS 地址<div className="inline"><input aria-label="RSS 地址" type="url" required placeholder="https://example.com/feed.xml" value={sourceURL} onChange={e=>{setSourceURL(e.target.value);setPreview(null)}}/><button disabled={busy||offline}>试采</button></div></label>
 {sourceConnector==='web'&&<label>声明式规则（JSON，留空可自动建议）<textarea aria-label="声明式规则" value={sourceRules} onChange={e=>setSourceRules(e.target.value)} placeholder='{"item":"article","title":"h2","link":"h2 a","time":"time","next":"a.next","max_pages":5}'/></label>}
 </form>{preview&&<div className="preview"><h3>试采成功 · {preview.count} 条</h3><p className="muted">类型：{preview.connector} · {preview.url}</p>{preview.rules&&<p className="muted">当前规则：{JSON.stringify(preview.rules)}</p>}<ul>{preview.items.map((i:any)=><li key={i.external_key}>{i.title}</li>)}</ul><p className="muted">{preview.warnings.join('；')}</p><label>订阅到主题<select aria-label="订阅到主题" value={target} onChange={e=>setTarget(e.target.value)}><option value="">请选择</option>{topics.map(t=><option key={t.id} value={t.id}>{t.name}</option>)}</select></label><label>初次回溯天数（0 表示仅新增）<input aria-label="初次回溯天数" type="number" min="0" max="365" value={days} onChange={e=>setDays(+e.target.value)}/></label><button className="primary" disabled={!target||busy||offline} onClick={()=>perform(async()=>{await api('/topics/'+target+'/subscriptions','POST',{preview_id:preview.preview_id,initial_days:days});setPreview(null);setSourceURL('');setSourceRules('');await refreshManagement();setNotice('订阅已保存，采集任务已加入队列')})}>确认订阅并采集</button></div>}</div>
 <div className="panel"><h2>来源发现候选</h2><p className="muted">主动搜索发现的候选只会出现在这里，确认试采后才会创建订阅。</p>{candidates.length===0?<p className="muted">暂无候选，可在“主题与设置”中运行一次来源发现。</p>:candidates.map(c=><div className="topic-settings" key={c.id}><h3>{c.url} <span className="tag">{c.topic_name}</span><span className="tag">{c.state==='subscribed'?'已订阅':c.state==='dismissed'?'已忽略':'待确认'}</span></h3><p>{c.reason}</p><p className="muted">来自 {c.provider} · 查询：{c.query}</p><ul>{(c.sample_links||[]).map((l:string)=><li key={l}><a href={l} target="_blank" rel="noopener noreferrer">{l}</a></li>)}</ul><div className="inline"><button disabled={busy||offline||c.state==='subscribed'} onClick={()=>perform(async()=>{await api('/source-candidates/'+c.id+'/subscribe','POST',{initial_days:days});await refreshManagement();setNotice('候选已订阅，采集任务已加入队列')})}>{c.state==='subscribed'?'已订阅':'试采并订阅'}</button><button disabled={busy||offline||c.state==='subscribed'} onClick={()=>perform(async()=>{await api('/source-candidates/'+c.id,'PATCH',{state:c.state==='dismissed'?'pending':'dismissed'},c.revision);await refreshManagement()})}>{c.state==='dismissed'?'恢复候选':'忽略'}</button></div></div>)}</div>
 <div className="panel"><h2>已订阅来源</h2>{sources.length===0?<p className="muted">暂无订阅</p>:<div className="table-wrap"><table><thead><tr><th>来源 / 主题</th><th>最近成功</th><th>状态</th><th>操作</th></tr></thead><tbody>{sources.map(s=><tr key={s.id}><td><div className="url">{s.url}</div><small>{s.connector} · {topics.find(t=>t.id===s.topic_id)?.name}</small></td><td>{time(s.last_success_at)}<br/><small>{s.recent_success_rate==null?'无记录':'近20次成功率 '+(Number(s.recent_success_rate)*100).toFixed(0)+'%'}</small></td><td>{s.last_error||(!s.enabled?'已暂停':s.initialized?'正常':'首次采集中')}</td><td><button onClick={()=>perform(async()=>{await api('/subscriptions/'+s.id,'PATCH',{enabled:!s.enabled},s.revision);await refreshManagement()})}>{s.enabled?'暂停':'启用'}</button></td></tr>)}</tbody></table></div>}</div></>}

 {page==='activity'&&<>
  <div className="panel">
   <div className="title-row"><h2>任务记录</h2><button onClick={()=>perform(async()=>{await loadRuns();await loadChanges()})}>刷新</button></div>
   <p className="muted">浏览器关闭后，服务器仍会定时采集。可按时间、主题与任务类型筛选，查看失败原因、阶段耗时与重试结果。</p>
   <div className="filter-grid">
    <label>任务类型<select aria-label="任务类型筛选" value={runFilter.kind} onChange={e=>setRunFilter({...runFilter,kind:e.target.value})}><option value="">全部类型</option>{runKindOptions.map(([v,n])=><option key={v} value={v}>{n}</option>)}</select></label>
    <label>主题<select aria-label="主题筛选" value={runFilter.topic_id} onChange={e=>setRunFilter({...runFilter,topic_id:e.target.value})}><option value="">全部主题</option>{topics.map(t=><option key={t.id} value={t.id}>{t.name}</option>)}</select></label>
    <label>开始时间<input aria-label="运行开始时间" type="datetime-local" value={runFilter.from} onChange={e=>setRunFilter({...runFilter,from:e.target.value})}/></label>
    <label>结束时间<input aria-label="运行结束时间" type="datetime-local" value={runFilter.to} onChange={e=>setRunFilter({...runFilter,to:e.target.value})}/></label>
   </div>
   {runs.length===0?<p>暂无任务</p>:<div className="table-wrap"><table><thead><tr><th>任务</th><th>触发</th><th>状态</th><th>时间 / 尝试</th><th>操作</th></tr></thead><tbody>{runs.map(r=><tr key={r.id}><td>{runKinds[r.kind]||r.kind}<br/><small>{topics.find(t=>t.id===r.topic_id)?.name||'共享任务'}</small></td><td>{triggerLabels[r.trigger]||r.trigger||'—'}</td><td><span className={'status '+r.status}>{labels[r.status]||r.status}</span>{r.error&&<p className="small">{r.error}</p>}</td><td>{time(r.created_at)}<br/><small>第 {r.attempt} 次尝试{r.duration_ms!=null?` · ${r.duration_ms} ms`:''}{r.status==='queued'?' · 下次 '+time(r.available_at):''}</small></td><td><button onClick={()=>perform(async()=>{setSelectedRun(await api('/runs/'+r.id))})}>详情</button>{['failed','partial'].includes(r.status)&&<button onClick={()=>perform(async()=>{await api('/runs/'+r.id+'/retry','POST',{});await refreshManagement()})}>重试</button>}</td></tr>)}</tbody></table></div>}
   {selectedRun&&<div className="expanded">
    <div className="title-row"><h3>任务详情</h3><button onClick={()=>{setSelectedRun(null);setDiag(null);setDiagStep('');setReplayStepID('')}}>关闭</button></div>
    <p className="muted">运行 ID：{selectedRun.id} · 触发：{triggerLabels[selectedRun.trigger]||selectedRun.trigger} · 尝试：{selectedRun.attempt} · 耗时：{selectedRun.duration_ms!=null?selectedRun.duration_ms+' ms':'—'}{selectedRun.parent_id?' · 来源运行：'+selectedRun.parent_id:''}</p>
    {selectedRun.error&&<p className="error">{selectedRun.error}</p>}
    {selectedRun.result?.coverage_note&&<p>{selectedRun.result.coverage_note}</p>}
    {selectedRun.usage&&selectedRun.usage.calls>0&&<p>模型调用 {selectedRun.usage.calls} 次（成功 {selectedRun.usage.succeeded_calls}，失败 {selectedRun.usage.failed_calls}）· 输入 {selectedRun.usage.input_tokens??'未知'} / 输出 {selectedRun.usage.output_tokens??'未知'} Token · 预估费用 {selectedRun.usage.estimated_cost==null?'未知':Number(selectedRun.usage.estimated_cost).toFixed(6)+' '+(selectedRun.usage.currencies||[]).join('/')}</p>}
    <h3>执行步骤</h3>
    {selectedRun.steps?.length===0&&<p className="muted">暂无步骤记录</p>}
    {selectedRun.steps?.map((st:any)=><div className="step-row" key={st.id}>
     <div><span className={'status '+st.status}>{labels[st.status]||st.status}</span> {st.source_url||st.connector||'步骤'} · 处理 {st.count} 条 · 耗时 {st.duration_ms!=null?st.duration_ms+' ms':'—'}{st.error_code?' · '+st.error_code:''}</div>
     <div className="inline wrap">
      {st.diagnostics_available&&<button disabled={busy||offline} onClick={()=>void loadDiagnostics(st.id)}>查看诊断</button>}
      {(selectedRun.kind==='subscription'||selectedRun.kind==='backfill')&&st.source_id&&<button disabled={busy||offline} onClick={()=>setReplayStepID(replayStepID===st.id?'':st.id)}>单步重跑</button>}
     </div>
     {replayStepID===st.id&&<div className="notice">单步重跑会重新抓取该来源，原文可能变化，并可能产生模型调用费用。<button className="primary" disabled={busy||offline} onClick={()=>void replayStep(st.id)}>确认重跑</button><button onClick={()=>setReplayStepID('')}>取消</button></div>}
     {diagStep===st.id&&diag&&<DiagnosticsView diag={diag} onClose={()=>{setDiag(null);setDiagStep('')}}/>}
    </div>)}
    {selectedRun.search_queries?.length>0&&<div><h3>搜索轮次</h3>{selectedRun.search_queries.map((q:any)=><p key={q.id}>第 {q.round} 轮 · {q.provider} · “{q.query}” · 命中 {q.hit_count} / 新增 {q.new_count} · {labels[q.status]||q.status}{q.error?' · '+q.error:''}</p>)}</div>}
   </div>}
  </div>
  <div className="panel">
   <div className="title-row"><h2>开发者模式</h2>{session.developer_mode&&<span className="tag">已开启 · 至 {time(session.developer_until)}</span>}</div>
   <p className="muted">默认关闭。重新验证管理员口令后开启 15 分钟，仅用于查看脱敏诊断摘要、模板版本、结构化错误与用量；不记录认证头、原始正文或密钥。</p>
   {session.developer_mode?<div className="inline wrap"><span className="status">开发者模式生效中</span><button disabled={busy||offline} onClick={()=>void disableDeveloper()}>关闭开发者模式</button></div>:<div>
    {!devOpen?<button disabled={busy||offline} onClick={()=>setDevOpen(true)}>开启开发者模式</button>:<form className="inline wrap" onSubmit={e=>{e.preventDefault();void enableDeveloper()}}><label>管理员口令<input aria-label="开发者模式口令" type="password" value={devPassword} onChange={e=>setDevPassword(e.target.value)} required/></label><button className="primary" disabled={busy||offline||!devPassword}>验证并开启</button><button type="button" onClick={()=>{setDevOpen(false);setDevPassword('')}}>取消</button></form>}
   </div>}
  </div>
  <div className="panel">
   <div className="title-row"><h2>变更记录</h2><button onClick={()=>perform(loadChanges)}>刷新</button></div>
   <p className="muted">自动修复规则、Provider 配置与配置导入都会记录差异，可回滚为新版本。</p>
   {changes.length===0?<p className="muted">暂无变更记录</p>:changes.map((c:any)=><div className="change-item" key={c.id}>
    <div className="inline wrap"><strong>{c.target}</strong><span className="tag">{c.actor}</span><span className="muted">{time(c.created_at)} · {c.before_version||'—'} → {c.after_version||'—'}{c.rollback_of?' · 回滚自 '+c.rollback_of:''}</span></div>
    {c.validation&&Object.keys(c.validation).length>0&&<p className="muted">校验：{JSON.stringify(c.validation)}</p>}
    {c.diff&&<details><summary>查看差异</summary><pre className="json-box">{JSON.stringify(c.diff,null,2)}</pre></details>}
    <button disabled={busy||offline} onClick={()=>void rollbackChange(c.id)}>回滚</button>
   </div>)}
  </div>
  <div className="panel"><h2>过滤记录</h2><p className="muted">明显无关的内容默认隐藏，可在此查看原因并恢复对应主题关联。</p>{filtered.length===0?<p className="muted">暂无过滤记录</p>:<div className="table-wrap"><table><thead><tr><th>文章 / 主题</th><th>过滤原因</th><th>操作</th></tr></thead><tbody>{filtered.map((f:any)=><tr key={f.topic_id+'-'+f.article_id}><td>{f.title_zh||f.title_original}<br/><small>{f.topic_name}</small></td><td>{f.filter_reason}</td><td><button disabled={busy||offline} onClick={()=>perform(async()=>{await api('/filtered/'+f.article_id+'/restore','POST',{topic_id:f.topic_id});await refreshManagement();setNotice('文章已恢复到该主题')})}>恢复</button></td></tr>)}</tbody></table></div>}</div></>}

 {page==='usage'&&<>
  <div className="panel">
   <div className="title-row"><h2>DeepSeek 调用用量</h2><button onClick={()=>perform(loadUsage)}>刷新</button></div>
   <p className="muted">每次真实调用单独计量。费用按配置价格快照估算，默认使用高峰单价上限，实际账单可能更低。未知用量或费用不记为零；共享分析不重复计费。费用按币种分组，缺失费用单列。</p>
   <div className="filter-grid">
    <label>Provider<select aria-label="用量 Provider" value={usageFilter.provider} onChange={e=>setUsageFilter({...usageFilter,provider:e.target.value})}><option value="">全部</option>{providers.map(p=><option key={p.id} value={p.id}>{p.id}</option>)}</select></label>
    <label>任务<select aria-label="用量任务" value={usageFilter.task} onChange={e=>setUsageFilter({...usageFilter,task:e.target.value})}><option value="">全部任务</option>{modelTasks.map(t=><option key={t} value={t}>{taskLabels[t]||t}</option>)}</select></label>
    <label>时区<input aria-label="用量时区" value={usageFilter.timezone} onChange={e=>setUsageFilter({...usageFilter,timezone:e.target.value})}/></label>
    <label>开始时间<input aria-label="用量开始时间" type="datetime-local" value={usageFilter.from} onChange={e=>setUsageFilter({...usageFilter,from:e.target.value})}/></label>
    <label>结束时间<input aria-label="用量结束时间" type="datetime-local" value={usageFilter.to} onChange={e=>setUsageFilter({...usageFilter,to:e.target.value})}/></label>
   </div>
   <div className="inline wrap"><button className="primary" disabled={busy||offline} onClick={()=>perform(loadUsage)}>应用筛选</button><span className="muted">统计时区：{usage?.today?.timezone||usageFilter.timezone}</span></div>
   {usage?.today&&<div className="home-stats">{usage.today.summary?.length?usage.today.summary.map((s:any,i:number)=><div key={i}><strong>{s.calls}</strong><span>{s.currency||'币种未知'} · 今日调用 · 成功 {s.succeeded_calls} / 失败 {s.failed_calls}</span><span>输入 {s.input_tokens??'未知'} / 输出 {s.output_tokens??'未知'} · 费用 {s.estimated_cost==null?'未知':Number(s.estimated_cost).toFixed(6)+' '+s.currency}</span></div>):<div><strong>0</strong><span>今日暂无调用</span></div>}</div>}
  </div>
  <div className="panel">
   <h2>按日与任务分组</h2>
   <div className="table-wrap"><table><thead><tr><th>日期 / 任务</th><th>Provider / 模型 / 范围</th><th>调用</th><th>输入 / 输出 Token</th><th>缓存命中 / 未命中</th><th>延迟</th><th>已知预估费用</th></tr></thead><tbody>{usage?.groups.map((g:any,i:number)=><tr key={i}><td>{g.day}<br/>{taskLabels[g.task]||g.task}<br/><small>{g.scope==='shared'?'共享':topics.find(t=>'topic/'+t.id===g.scope)?.name||g.scope}</small></td><td>{g.provider||'—'}<br/><small>{g.model}</small></td><td>{g.calls}<br/><small>成功 {g.succeeded_calls} · 失败 {g.failed_calls} · {g.unknown_usage_calls} 次未知用量</small></td><td>{g.input_tokens??'未知'} / {g.output_tokens??'未知'}</td><td>{g.cache_hit_tokens??'—'} / {g.cache_miss_tokens??'—'}</td><td>{g.avg_latency_ms??'—'} / {g.max_latency_ms??'—'} ms</td><td>{g.estimated_cost===null?'未知':Number(g.estimated_cost).toFixed(6)+' '+(g.currency||'')}<br/><small>{g.unknown_cost_calls} 次费用未知</small></td></tr>)}</tbody></table></div>
  </div>
  <div className="panel"><h2>最近调用</h2>{usage?.items.length===0&&<p>尚无模型调用</p>}{usage?.items.map((u:any)=><div className="usage-row" key={u.attempt_id}><span>{time(u.called_at)} · {taskLabels[u.task]||u.task} · {u.provider||'—'} / {u.model}</span><span>{labels[u.status]||u.status} · {u.latency_ms??'—'} ms · {u.cost==null?'费用未知':Number(u.cost).toFixed(6)+' '+(u.currency||'')}</span></div>)}</div>
 </>}

 {page==='settings'&&<><div className="panel"><h2>主题与采集周期</h2>{topics.map(t=>{const topicSchedules=schedules.filter(s=>s.topic_id===t.id);const subSc=topicSchedules.find(s=>s.kind==='subscription');const searchSc=topicSchedules.find(s=>s.kind==='search');const discoverySc=topicSchedules.find(s=>s.kind==='discovery');const cfg=t.config||{};return <div className="topic-settings" key={t.id}><h3>{t.name} <span className="tag">{t.enabled?'启用':'暂停'}</span></h3><p>{t.description}</p><p className="muted">关注：{cfg.interests?.join('、')||'根据描述'} · 排除：{cfg.exclude?.join('、')||'无'} · 搜索：{cfg.search_mode||'off'}{cfg.allowed_providers?.length?'（'+cfg.allowed_providers.join('、')+'）':''}</p>
 {topicSchedules.map(sc=><form key={sc.id+'-'+sc.revision} className="inline wrap" onSubmit={e=>{e.preventDefault();const f=new FormData(e.currentTarget);perform(async()=>{await api('/schedules/'+sc.id,'PUT',{interval_minutes:Number(f.get('minutes')),enabled:f.get('enabled')==='on',timezone:sc.timezone},sc.revision);await refreshManagement();setNotice('采集计划已更新')})}}><span className="tag">{scheduleKinds[sc.kind]||sc.kind}</span><label>每 <input name="minutes" type="number" min="1" max="10080" defaultValue={sc.interval_minutes} key={sc.revision}/> 分钟</label><label><input type="checkbox" name="enabled" defaultChecked={sc.enabled}/> 自动</label><button disabled={busy}>保存周期</button><span className="muted">下次：{time(sc.next_run_at)}</span></form>)}
 <div className="inline wrap"><button disabled={busy||!t.enabled} onClick={()=>perform(async()=>{await api('/runs','POST',{kind:'subscription',topic_id:t.id});setNotice('采集任务已加入队列');await refreshManagement()})}>立即采集</button><button disabled={busy||!t.enabled} onClick={()=>perform(async()=>{await api('/runs','POST',{kind:'search',topic_id:t.id});setNotice('搜索任务已加入队列');await refreshManagement()})}>立即搜索</button><button disabled={busy||!t.enabled} onClick={()=>perform(async()=>{await api('/runs','POST',{kind:'discovery',topic_id:t.id});setNotice('来源发现任务已加入队列');await refreshManagement()})}>立即发现</button><button disabled={busy||!t.enabled} onClick={()=>generateEdition(t.id,'top10')}>立即 Top 10</button><button disabled={busy||!t.enabled} onClick={()=>generateEdition(t.id,'brief')}>立即简报</button><button disabled={busy} onClick={()=>perform(async()=>{await api('/topics/'+t.id,'PATCH',{enabled:!t.enabled},t.revision);await refreshTopics()})}>{t.enabled?'暂停主题':'启用主题'}</button></div>
 <details style={{marginTop:12}}><summary>编辑主题与搜索配置</summary><form key={'edit-'+t.id+'-'+t.revision} onSubmit={e=>{e.preventDefault();const f=new FormData(e.currentTarget);perform(async()=>{const mode=String(f.get('search_mode')||'off');const weights:Record<string,number>={};for(const dim of Object.keys(defaultWeights)){const v=Number(f.get('weight_'+dim));if(!Number.isNaN(v))weights[dim]=v}await api('/topics/'+t.id,'PATCH',{name:String(f.get('name')||''),description:String(f.get('description')||''),interests:String(f.get('interests')||'').split('\n').map(s=>s.trim()).filter(Boolean),exclude:String(f.get('exclude')||'').split('\n').map(s=>s.trim()).filter(Boolean),search_mode:mode,allowed_providers:f.getAll('allowed_provider').map(String),search_queries:String(f.get('search_queries')||'').split('\n').map(s=>s.trim()).filter(Boolean),search_window_days:Number(f.get('search_window_days')||7),search_interval_minutes:Number(f.get('search_interval_minutes')||360),search_enabled:f.get('search_enabled')==='on',discovery_interval_minutes:Number(f.get('discovery_interval_minutes')||1440),discovery_enabled:f.get('discovery_enabled')==='on',weights},t.revision);await refreshTopics();await refreshManagement();setNotice('主题与搜索配置已更新')})}}>
 <label>主题名称<input name="name" required maxLength={80} defaultValue={t.name}/></label><label>兴趣描述<textarea name="description" defaultValue={t.description}/></label><label>关注方向（每行一项）<textarea name="interests" defaultValue={(cfg.interests||[]).join('\n')}/></label><label>排除方向（每行一项）<textarea name="exclude" defaultValue={(cfg.exclude||[]).join('\n')}/></label>
 <div className="inline wrap"><span>评分权重</span>{Object.entries(dims).map(([k,n])=><label key={k}>{n}<input name={'weight_'+k} type="number" min="0" max="1000" step="1" defaultValue={cfg.weights?.[k]??defaultWeights[k]}/></label>)}</div>
 <label>主动搜索<select name="search_mode" defaultValue={cfg.search_mode||'off'}><option value="off">关闭</option><option value="static">静态查询</option><option value="dynamic">动态搜索</option><option value="multi_round">多轮搜索</option></select></label>
 <div className="inline wrap"><span>允许的搜索服务</span>{searchProviders.map(p=><label key={p.id}><input type="checkbox" name="allowed_provider" value={p.id} defaultChecked={(cfg.allowed_providers||[]).includes(p.id)}/> {p.id}{p.configured?'':'（未配置）'}</label>)}</div>
 <label>静态查询（每行一条）<textarea name="search_queries" defaultValue={(cfg.search_queries||[]).join('\n')}/></label>
 <div className="inline wrap"><label>搜索时间窗（天）<input name="search_window_days" type="number" min="1" max="365" defaultValue={cfg.search_window_days||7}/></label><label>搜索周期（分钟）<input name="search_interval_minutes" type="number" min="1" max="10080" defaultValue={searchSc?.interval_minutes||360}/></label><label><input type="checkbox" name="search_enabled" defaultChecked={searchSc?.enabled??false}/> 自动搜索</label><label>发现周期（分钟）<input name="discovery_interval_minutes" type="number" min="1" max="10080" defaultValue={discoverySc?.interval_minutes||1440}/></label><label><input type="checkbox" name="discovery_enabled" defaultChecked={discoverySc?.enabled??false}/> 自动发现</label></div>
 <button className="primary" disabled={busy}>保存主题配置</button></form></details>
 <details style={{marginTop:12}}><summary>历史回溯</summary><form className="inline wrap" onSubmit={e=>{e.preventDefault();const f=new FormData(e.currentTarget);perform(async()=>{const start=new Date(String(f.get('start'))).toISOString();const end=new Date(String(f.get('end'))).toISOString();await api('/runs','POST',{kind:'backfill',topic_id:t.id,range:{start,end}});setNotice('回溯任务已加入队列');await refreshManagement()})}}><label>开始<input name="start" type="datetime-local" required defaultValue={toLocalInput(new Date(Date.now()-7*86400000))}/></label><label>结束<input name="end" type="datetime-local" required defaultValue={toLocalInput(new Date())}/></label><button disabled={busy||!t.enabled}>开始回溯</button></form></details>
 </div>})}{!topics.length&&<button onClick={()=>setDialog(true)}>创建第一个主题</button>}</div><div className="panel"><h2>模型与搜索服务</h2><ProviderPanel providers={providers} routes={providerRoutes} tasks={modelTasks} searchProviders={searchProviders} busy={busy} offline={offline} perform={perform} setNotice={setNotice} onRefresh={providerChanged}/></div><div className="panel"><h2>配置导入导出</h2><ConfigPanel busy={busy} offline={offline} perform={perform} setNotice={setNotice} onApplied={configApplied}/></div></>}

 </section></main><dialog ref={dialogRef} onCancel={()=>setDialog(false)}><form onSubmit={e=>{e.preventDefault();perform(async()=>{const t=await api<Topic>('/topics','POST',{name,description,interests:interests.split('\n').map(s=>s.trim()).filter(Boolean),exclude:exclude.split('\n').map(s=>s.trim()).filter(Boolean),search_mode:searchMode,allowed_providers:allowedProviders,search_queries:searchQueries.split('\n').map(s=>s.trim()).filter(Boolean),search_window_days:7,interval_minutes:interval});await refreshTopics();setDialog(false);setTarget(t.id);navigate('sources');setNotice('主题已创建，下一步添加来源')})}}><div className="title-row"><h2>创建关注主题</h2><button type="button" aria-label="关闭主题窗口" onClick={()=>setDialog(false)}>×</button></div><label>主题名称<input aria-label="主题名称" required maxLength={80} value={name} onChange={e=>setName(e.target.value)}/></label><label>兴趣描述<textarea aria-label="兴趣描述" value={description} onChange={e=>setDescription(e.target.value)} placeholder="例如：数据库存储引擎、PostgreSQL 新版本及工程实践"/></label><button type="button" disabled={!description||busy||!!draftRun} onClick={()=>perform(async()=>{const r=await api('/topic-drafts','POST',{description});setDraftRun(r.run_id)})}>{draftRun?'AI 正在整理…':'用 AI 生成可编辑草稿'}</button><label>关注方向（每行一项）<textarea aria-label="关注方向" value={interests} onChange={e=>setInterests(e.target.value)}/></label><label>排除方向（每行一项）<textarea aria-label="排除方向" value={exclude} onChange={e=>setExclude(e.target.value)}/></label>{questions.length>0&&<p className="notice">待确认：{questions.join('；')}</p>}<label>采集周期（分钟）<input type="number" min="1" max="10080" required value={interval} onChange={e=>setIntervalMinutes(+e.target.value)}/></label><label>主动搜索<select aria-label="主动搜索" value={searchMode} onChange={e=>setSearchMode(e.target.value)}><option value="off">关闭</option><option value="static">静态查询</option><option value="dynamic">动态搜索</option><option value="multi_round">多轮搜索</option></select></label>{searchProviders.length>0&&<div className="inline wrap"><span>允许的搜索服务</span>{searchProviders.map(p=><label key={p.id}><input type="checkbox" checked={allowedProviders.includes(p.id)} onChange={e=>setAllowedProviders(prev=>e.target.checked?[...prev,p.id]:prev.filter(x=>x!==p.id))}/> {p.id}{p.configured?'':'（未配置）'}</label>)}</div>}<label>静态查询（每行一条，可选）<textarea aria-label="静态查询" value={searchQueries} onChange={e=>setSearchQueries(e.target.value)} placeholder="例如：PostgreSQL storage engine"/></label><p className="muted">草稿不会自动生效。确认后创建主题，再试采并订阅来源。</p>{error&&<p role="alert" className="error">{error}</p>}<button className="primary full" disabled={busy||offline||!!draftRun}>确认并创建主题</button></form></dialog></div>
}
createRoot(document.getElementById('root')!).render(<App/>);
