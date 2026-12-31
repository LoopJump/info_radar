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
 if(!response.ok){if(response.status===401&&!path.startsWith('/developer/session'))window.dispatchEvent(new Event('radar:unauthorized'));throw new APIError(response.status,data.message||'操作失败')}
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
export type EditionCoverage={total_sources:number;succeeded_sources:number;failed_sources:number;sources_status:string;failed:{source_id:string;url:string;error:string}[];search:{total:number;failed:number;status:string};analysis_pending:number;data_cutoff?:string;note?:string};
export type Edition={id:string;scope:string;kind:'top10'|'brief';window_start:string;window_end:string;timezone:string;created_at:string;updated_at:string;current_version?:number;status?:string;coverage?:EditionCoverage;change_note?:string|null;input_digest?:string;version_created_at?:string;summary?:string|null;versions_count?:number;item_count?:number;claim_count?:number};
export type EditionItem={rank:number;article_id:string;citation_key:string;title_snapshot:string;source_url:string;score_snapshot?:number|null;topic_id?:string|null;event_id?:string|null;current_title_zh?:string|null;current_title_original?:string|null;current_url?:string|null;merged_into?:string|null};
export type EditionVersion={id:string;edition_id?:string;version:number;status:'published'|'partial';coverage?:EditionCoverage;body?:any;change_note?:string|null;input_digest?:string;current?:boolean;created_at:string;summary?:string|null;item_count?:number;claim_count?:number};
export type EditionDiff={from_version:number|null;added_items:{article_id:string;title_snapshot:string;citation_key:string}[];removed_items:{article_id:string;title_snapshot:string;citation_key:string}[];added_claims:string[];removed_claims:string[]};
export type EditionDetail={edition:Edition;version:EditionVersion;items:EditionItem[];diff?:EditionDiff;versions_count?:number;as_of?:string};
export type HomeTopic={id:string;name:string;description:string;enabled:boolean;today_new:number;unseen:number;visible_total:number;pending_count:number;filtered_count:number;coverage:EditionCoverage};
export type Home={as_of:string;today:{start:string;end:string;timezone:string;new_articles:number;unseen_articles:number;topics:number};topics:HomeTopic[];top10:EditionDetail|null;brief:EditionDetail|null;coverage:EditionCoverage};
