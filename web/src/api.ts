let csrf = '';
export class APIError extends Error { constructor(public status:number, message:string){super(message)} }
export async function api<T=any>(path:string, method='GET', body?:unknown, revision?:number):Promise<T>{
 const headers:Record<string,string>={};
 if(body!==undefined)headers['Content-Type']='application/json';
 if(method!=='GET'){headers['X-CSRF-Token']=csrf;headers['Idempotency-Key']=crypto.randomUUID()}
 if(revision!==undefined)headers['If-Match']=String(revision);
 let response:Response;
 try {response=await fetch('/api/v1'+path,{method,headers,credentials:'same-origin',body:body===undefined?undefined:JSON.stringify(body)})}
 catch {throw new APIError(0,'网络连接失败，请检查连接后重试')}
 const data=await response.json();
 if(!response.ok){if(response.status===401)window.dispatchEvent(new Event('radar:unauthorized'));throw new APIError(response.status,data.message||'操作失败')}
 if(data.csrf_token)csrf=data.csrf_token;
 return data as T;
}
export type Topic={id:string;name:string;description:string;enabled:boolean;revision:number;config:{interests:string[];exclude:string[];questions?:string[];search_mode?:string;allowed_providers?:string[];search_queries?:string[];search_window_days?:number;weights?:Record<string,number>}};
export type Feedback={id:string;scope:string;action:'like'|'dislike';reason:string;occurred_at?:string};
export type RelatedArticle={article_id:string;title_zh?:string|null;title_original:string;role:string;delta_note:string};
export type ScoreDetail={weights?:Record<string,number>;weight_version?:string;contributions?:Record<string,number>;missing?:string[];relevance_reason?:string;fallback?:boolean;fallback_reason?:string;event_id?:string;event_role?:string;event_delta?:string;novelty_note?:string;novelty_score?:number};
export type Card={article_id:string;title_original:string;title_zh:string;summary_zh:string;canonical_url:string;published_at:string|null;first_ready_at:string;score:number;scores:Record<string,number|null>;score_detail?:ScoreDetail;score_version?:string;score_topic_id?:string;exploration?:boolean;explanation:string;origin:string;state:'unseen'|'seen'|'read';saved:boolean;revision:number;topics:{id:string;name:string}[];labels:string[];analysis:{basis:string;reason:string};sources:{id:string;url:string}[];event_id?:string|null;event_title?:string|null;event_role?:string|null;event_delta?:string|null;related?:RelatedArticle[];feedback?:Feedback[]};
export type Feed={items:Card[];next_cursor:string|null;total:number;pending_count:number;filtered_count:number;as_of:string};
export type ArticleDetail=Card&{published_at?:string|null;first_seen_at?:string;authors?:string[];topics?:{id:string;name:string}[];topic_scores?:any[];event?:{id:string;title:string;summary:string;role:string;delta_note:string;related:RelatedArticle[]}|null;deep_analysis?:{id:string;status:string;result?:any;error?:string|null;limitation?:string|null;updated_at?:string}|null;analysis?:any};
export type PreferenceVersion={id:string;scope:string;kind:'explicit'|'learned';version:number;values:{tags?:Record<string,number>;types?:Record<string,number>;depths?:Record<string,number>;sources?:Record<string,number>};evidence_refs:string[];input_cutoff:string;config_version:string;active:boolean;created_at:string};
export type Preferences={scope:string;topic_id:string;explicit:PreferenceVersion|null;learned:PreferenceVersion|null;effective:Record<string,Record<string,number>>;layers:Record<string,string>;history:PreferenceVersion[];reset_at:Record<string,string|null>};
