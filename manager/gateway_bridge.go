package main

import "strings"

// gatewayBridgeScript returns the browser-side bridge injected only into the
// Agent2API panel served through the fnOS unified gateway. It prefixes
// runtime-constructed same-origin URLs and moves Authorization to x-api-key,
// because the fnOS gateway reserves Authorization for its own NAS session.
func gatewayBridgeScript(prefix gatewayPrefix) string {
	var b strings.Builder
	b.WriteString(`<script data-fn-gateway-bridge="1">(function(){`)
	b.WriteString(`if(window.__fnGatewayBridgeReady)return;window.__fnGatewayBridgeReady=1;`)
	b.WriteString(`var P=`)
	b.WriteString(jsStringLiteral(prefix.Path))
	b.WriteString(`;window.__fnGatewayBase=P;`)
	b.WriteString(gatewayBridgeBody)
	b.WriteString(`})();</script>`)
	return b.String()
}

func jsStringLiteral(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '/', r == '-', r == '_', r == '.', r == '~':
			b.WriteRune(r)
		default:
			const hex = "0123456789abcdef"
			b.WriteString(`\u`)
			b.WriteByte(hex[(r>>12)&0xF])
			b.WriteByte(hex[(r>>8)&0xF])
			b.WriteByte(hex[(r>>4)&0xF])
			b.WriteByte(hex[r&0xF])
		}
	}
	b.WriteByte('"')
	return b.String()
}

// Keep this JS free of backticks because it is embedded in a Go raw string.
const gatewayBridgeBody = `
function safe(fn){try{return fn()}catch(e){return null}}
function already(p){return p===P||p.indexOf(P+'/')===0}
var BASE=safe(function(){return new URL(P+'/',window.location.href).toString()})||window.location.href;
function toGw(v){
  if(v===null||v===undefined||v==='')return null;
  var s=String(v).trim();
  if(/^(blob:|data:|javascript:|about:|#)/i.test(s))return null;
  var u; try{u=new URL(s,BASE)}catch(e){return null}
  if(!/^(https?|wss?):$/.test(u.protocol))return null;
  if(u.origin!==window.location.origin)return null;
  if(already(u.pathname))return null;
  u.pathname=P+(u.pathname.charAt(0)==='/'?u.pathname:'/'+u.pathname);
  return u;
}
function str(v){var u=toGw(v);return u?u.toString():null}
function bareSecret(v){
  var s=String(v===null||v===undefined?'':v).trim();
  return s.replace(/^Bearer\s+/i,'');
}
function migrateHeaders(h){
  var out=safe(function(){
    if(!h)return null;
    if(typeof Headers!=='undefined'&&h instanceof Headers){
      var v=h.get('authorization');
      if(v){h.delete('authorization');if(!h.get('x-api-key'))h.set('x-api-key',bareSecret(v));}
      return h;
    }
    var nh=new Headers();
    if(typeof h.forEach==='function'&&!Array.isArray(h)){h.forEach(function(val,key){nh.append(key,val)});}
    else if(Array.isArray(h)){h.forEach(function(pair){if(pair&&pair.length===2)nh.append(pair[0],pair[1])});}
    else if(typeof h==='object'){Object.keys(h).forEach(function(k){nh.append(k,h[k])});}
    else return null;
    var raw=nh.get('authorization');
    if(raw){nh.delete('authorization');if(!nh.get('x-api-key'))nh.set('x-api-key',bareSecret(raw));}
    return nh;
  });
  return out||h;
}
if(window.fetch){
  var _f=window.fetch;
  window.fetch=function(input,init){
    safe(function(){
      if(typeof input==='string'){
        var s=str(input);if(s)input=s;
        if(init&&init.headers)init.headers=migrateHeaders(init.headers);
        return;
      }
      if(input&&input.url){
        var s2=str(input.url);
        var h2=input.headers?migrateHeaders(input.headers):null;
        if(s2||h2){
          try{
            input=new Request(s2||input.url,{
              method:input.method,headers:h2||input.headers,body:input.body,
              mode:input.mode,credentials:input.credentials,cache:input.cache,
              redirect:input.redirect,referrer:input.referrer,
              referrerPolicy:input.referrerPolicy,integrity:input.integrity,
              keepalive:input.keepalive,signal:input.signal,duplex:input.duplex
            });
          }catch(e){}
        }
        return;
      }
      if(init&&init.headers)init.headers=migrateHeaders(init.headers);
    });
    return _f.call(window,input,init);
  };
}
if(window.XMLHttpRequest){
  var _o=XMLHttpRequest.prototype.open;
  XMLHttpRequest.prototype.open=function(m,u){
    var s=safe(function(){return str(u)});
    if(s)arguments[1]=s;
    return _o.apply(this,arguments);
  };
  if(XMLHttpRequest.prototype.setRequestHeader){
    var _srh=XMLHttpRequest.prototype.setRequestHeader;
    XMLHttpRequest.prototype.setRequestHeader=function(name,value){
      if(typeof name==='string'&&/^authorization$/i.test(name)){
        return _srh.call(this,'x-api-key',bareSecret(value));
      }
      return _srh.call(this,name,value);
    };
  }
}
if(window.WebSocket){
  var _W=window.WebSocket;
  var W=function(url,protocols){
    var fixed=safe(function(){
      var u=new URL(String(url),BASE);
      var wp=(window.location.protocol==='https:'?'wss:':'ws:');
      if(u.protocol!==wp)return null;
      if(u.hostname!==window.location.hostname)return null;
      if(u.port!==window.location.port)return null;
      if(already(u.pathname))return null;
      u.pathname=P+(u.pathname.charAt(0)==='/'?u.pathname:'/'+u.pathname);
      return u.toString();
    });
    return protocols===undefined?new _W(fixed||url):new _W(fixed||url,protocols);
  };
  W.prototype=_W.prototype;
  ['CONNECTING','OPEN','CLOSING','CLOSED'].forEach(function(k){try{W[k]=_W[k]}catch(e){}});
  window.WebSocket=W;
}
if(window.EventSource){
  var _E=window.EventSource;
  var E=function(url,cfg){
    var fixed=safe(function(){return str(url)});
    return cfg===undefined?new _E(fixed||url):new _E(fixed||url,cfg);
  };
  E.prototype=_E.prototype;
  window.EventSource=E;
}
function rewriteHtml(strHtml){
  return safe(function(){
    if(typeof strHtml!=='string'||strHtml.indexOf('/')<0)return strHtml;
    return strHtml.replace(/(\b(?:src|href|action|poster)\s*=\s*["'])(\/(?!\/)[^"']*)/gi,
      function(m,p1,p2){
        if(already(p2))return m;
        return p1+P+p2;
      });
  })||strHtml;
}
try{
  var _ih=Object.getOwnPropertyDescriptor(Element.prototype,'innerHTML');
  if(_ih&&_ih.set){
    var oldIH=_ih.set;
    Object.defineProperty(Element.prototype,'innerHTML',{
      configurable:true,enumerable:_ih.enumerable,get:_ih.get,
      set:function(v){return oldIH.call(this,rewriteHtml(v))}
    });
  }
}catch(e){}
try{
  var _iah=Element.prototype.insertAdjacentHTML;
  Element.prototype.insertAdjacentHTML=function(pos,html){
    return _iah.call(this,pos,rewriteHtml(html));
  };
}catch(e){}
try{
  if(window.Worker){
    var _K=window.Worker;
    var K=function(url,opts){
      var fixed=safe(function(){return str(url)});
      return opts===undefined?new _K(fixed||url):new _K(fixed||url,opts);
    };
    K.prototype=_K.prototype;
    window.Worker=K;
  }
}catch(e){}
try{
  var _ps=history.pushState,_rs=history.replaceState;
  function fixState(u){
    return safe(function(){
      if(u===null||u===undefined)return u;
      var s=str(u);return s||u;
    })||u;
  }
  history.pushState=function(st,t,u){return _ps.call(this,st,t,fixState(u))};
  history.replaceState=function(st,t,u){return _rs.call(this,st,t,fixState(u))};
}catch(e){}
try{
  var _sa=Element.prototype.setAttribute;
  Element.prototype.setAttribute=function(n,v){
    if(/^(src|href|action|poster|data)$/i.test(n)){
      var s=safe(function(){return str(v)});if(s)v=s;
    }
    return _sa.call(this,n,v);
  };
}catch(e){}
var PROPS=[['HTMLImageElement','src'],['HTMLImageElement','srcset'],['HTMLLinkElement','href'],
  ['HTMLScriptElement','src'],['HTMLIFrameElement','src'],['HTMLMediaElement','src'],
  ['HTMLVideoElement','poster'],['HTMLSourceElement','src'],['HTMLSourceElement','srcset'],
  ['HTMLFormElement','action'],['HTMLObjectElement','data'],['HTMLEmbedElement','src']];
PROPS.forEach(function(pair){
  try{
    var Ctor=window[pair[0]];if(!Ctor)return;
    var d=Object.getOwnPropertyDescriptor(Ctor.prototype,pair[1]);if(!d||!d.set)return;
    var oldSet=d.set;
    Object.defineProperty(Ctor.prototype,pair[1],{
      configurable:true,enumerable:d.enumerable,
      get:d.get,
      set:function(v){
        var s=safe(function(){return str(v)});
        return oldSet.call(this,s||v);
      }
    });
  }catch(e){}
});
if(window.navigation&&window.navigation.addEventListener){
  try{
    window.navigation.addEventListener('navigate',function(ev){
      safe(function(){
        if(ev.hashChange||ev.downloadRequest||ev.formData)return;
        if(!ev.cancelable)return;
        var u=new URL(ev.destination.url);
        if(u.origin!==window.location.origin)return;
        if(already(u.pathname))return;
        var p=u.pathname;
        var internal=p==='/'||p==='/index.html'||p==='/login'||p==='/login.html'||
          p==='/m'||p==='/m.html'||p.indexOf('/m/')===0||p.indexOf('/api/')===0;
        if(!internal)return;
        ev.preventDefault();
        window.location.assign(P+p+u.search+u.hash);
      });
    });
  }catch(e){}
}
document.addEventListener('click',function(ev){
  if(ev.defaultPrevented)return;
  var a=safe(function(){
    var el=ev.target;
    while(el&&el.tagName!=='A')el=el.parentElement;
    return el;
  });
  if(!a||!a.getAttribute)return;
  var href=a.getAttribute('href');
  if(!href||href.charAt(0)==='#'||/^[a-z]+:/i.test(href))return;
  if(a.target&&a.target!=='_self')return;
  var s=safe(function(){return str(href)});
  if(s)ev.preventDefault(),window.location.assign(s);
},false);
`
