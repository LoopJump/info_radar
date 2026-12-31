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
export type Topic={id:string;name:string;description:string;enabled:boolean;revision:number;config:{interests:string[];exclude:string[];questions?:string[];search_mode?:string;allowed_providers?:string[];search_queries?:string[];search_window_days?:number}};
export type Card={article_id:string;title_original:string;title_zh:string;summary_zh:string;canonical_url:string;published_at:string|null;first_ready_at:string;score:number;scores:Record<string,number|null>;explanation:string;origin:string;state:'unseen'|'seen'|'read';saved:boolean;revision:number;topics:{id:string;name:string}[];labels:string[];analysis:{basis:string;reason:string};sources:{id:string;url:string}[]};
export type Feed={items:Card[];next_cursor:string|null;total:number;pending_count:number;filtered_count:number;as_of:string};
