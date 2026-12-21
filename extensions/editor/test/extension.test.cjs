const {test}=require('node:test');
const assert=require('node:assert/strict');
const fs=require('node:fs');
const path=require('node:path');
const os=require('node:os');
const Module=require('node:module');
const {execFileSync}=require('node:child_process');
const base=path.resolve(__dirname,'..');
function repository(root){
 fs.mkdirSync(root,{recursive:true});
 const git=(...args)=>execFileSync('git',args,{cwd:root,stdio:'ignore'});
 git('init','-q');fs.writeFileSync(path.join(root,'.gitignore'),'.coord/\n');fs.writeFileSync(path.join(root,'work.mjs'),'export const base = true;\n');
 git('add','.');git('-c','user.name=Fixture','-c','user.email=fixture@example.invalid','commit','-qm','fixture');return root;
}
async function fixture(options={}){
 const temp=fs.mkdtempSync(path.join(os.tmpdir(),'kith-editor-'));
 const root=repository(path.join(temp,'repo')),home=path.join(temp,'home');fs.mkdirSync(home);
 const oldHome=process.env.HOME;process.env.HOME=home;
 const events={registered:[],unregistered:[],output:'',bar:{text:'',tooltip:'',backgroundColor:undefined},commands:new Map(),executed:[],webviewProvider:null,postedMessages:[],decorationProvider:null,decorationFires:0,configListeners:[]};
 let fleetDecorations=options.fleetDecorations!==false;
 class Disposable{constructor(fn=()=>{}){this.fn=fn;}dispose(){this.fn();}}
 class Emitter{constructor(){this._listeners=[];this.event=fn=>{this._listeners.push(fn);return new Disposable(()=>{this._listeners=this._listeners.filter(l=>l!==fn);});};}fire(v){for(const fn of this._listeners)fn(v);}dispose(){this._listeners=[];}}
 class TreeItem{constructor(label,collapsible){this.label=label;this.collapsibleState=collapsible;}}
 const TreeItemCollapsibleState={None:0,Collapsed:1,Expanded:2};
 class ThemeIcon{constructor(id,color){this.id=id;this.color=color;}}
 class ThemeColor{constructor(id){this.id=id;}}
 const Uri={file:p=>({scheme:'file',fsPath:p})};
 const config={get:(key,fallback)=>key==='mcp.enabled'?true:key==='mcp.profile'?(options.profile??'compact'):key==='fleetDecorations'?fleetDecorations:fallback,inspect:()=>({globalValue:options.badNode?path.join(temp,'missing-node'):process.execPath})};
 const vscode={Disposable,EventEmitter:Emitter,StatusBarAlignment:{Left:1},Uri,
  window:{createOutputChannel:()=>({replace:t=>events.output=t,show(){},dispose(){}}),createStatusBarItem:()=>({set text(v){events.bar.text=v;},get text(){return events.bar.text;},set tooltip(v){events.bar.tooltip=v;},set backgroundColor(v){events.bar.backgroundColor=v;},set command(v){events.bar.command=v;},show(){},dispose(){}}),
   showWarningMessage:async(_msg,_opts,action)=>options.confirmAction===false?undefined:action,
   showInformationMessage:async()=>undefined,
   registerWebviewViewProvider:(id,provider,opts)=>{events.webviewProvider={id,provider,opts};return new Disposable();},
   registerFileDecorationProvider:(provider)=>{events.decorationProvider=provider;provider.onDidChangeFileDecorations(()=>{events.decorationFires++;});return new Disposable();}},
  workspace:{isTrusted:options.trusted!==false,workspaceFolders:[{uri:{scheme:'file',fsPath:root}}],getConfiguration:()=>config,
   onDidChangeWorkspaceFolders:()=>new Disposable(),onDidGrantWorkspaceTrust:()=>new Disposable(),
   onDidChangeConfiguration:(fn)=>{events.configListeners.push(fn);return new Disposable();}},
  commands:{registerCommand:(name,fn)=>{events.commands.set(name,fn);return new Disposable();},executeCommand:async(name,...args)=>{events.executed.push({name,args});return undefined;}},
  TreeItem,TreeItemCollapsibleState,ThemeIcon,ThemeColor,
  lm:{registerMcpServerDefinitionProvider:(id,provider)=>{events.registered.push({id,provider});return new Disposable(()=>events.unregistered.push(id));},mcpServerDefinitions:[]},
  McpStdioServerDefinition:class{constructor(label,command,args,env,version){Object.assign(this,{label,command,args,env,version});}},
 };
 const setFleetDecorations=(enabled)=>{fleetDecorations=enabled;for(const fn of events.configListeners)fn({affectsConfiguration:k=>k==='kith.fleetDecorations'});};
 if(options.cursor)vscode.cursor={mcp:{registerServer:c=>events.registered.push(c),unregisterServer:n=>events.unregistered.push(n)}};
 const ctx={extensionPath:base,asAbsolutePath:p=>path.join(base,p),subscriptions:[],extension:{packageJSON:{version:require('../package.json').version}}};
 if(options.manual){const dir=path.join(root,options.cursor?'.cursor':'.vscode');fs.mkdirSync(dir);fs.writeFileSync(path.join(dir,'mcp.json'),'{ // preserve comment\n "servers":{"kith":{"command":"custom"},"peer":{"env":{"TOKEN":"fixture-private"}}},\n}');}
 if(options.workspaceConfig){const file=path.join(temp,'existing.code-workspace');fs.writeFileSync(file,'{"mcp":{"servers":{"Kith":null}},"folders":[]}');vscode.workspace.workspaceFile={scheme:'file',fsPath:file};}
 if(options.malformed){const dir=path.join(root,'.vscode');fs.mkdirSync(dir);fs.writeFileSync(path.join(dir,'mcp.json'),'{"servers":{"kith":{"env":{"TOKEN":"fixture-private"}}}');}
 if(options.overlap){const peer=path.join(root,'.coord/worktrees/peer');execFileSync('git',['worktree','add','-qb','peer',peer],{cwd:root});fs.writeFileSync(path.join(root,'work.mjs'),'export const left = true;\n');fs.writeFileSync(path.join(peer,'work.mjs'),'export const right = true;\n');events.peer=peer;}
 const load=Module._load;
 Module._load=function(request,...args){return request==='vscode'?vscode:load.call(this,request,...args);};
 delete require.cache[require.resolve('../dist/extension.cjs')];
 let api;
 try{api=require('../dist/extension.cjs').activate(ctx);}finally{Module._load=load;}
 try{await api.ready;}catch(error){await close();throw error;}
 async function close(){for(const item of ctx.subscriptions.reverse())item.dispose();if(oldHome===undefined)delete process.env.HOME;else process.env.HOME=oldHome;fs.rmSync(temp,{recursive:true,force:true});}
 return{root,home,events,api,close,setFleetDecorations};
}
test('VS Code registration uses the bundled server and observations create no project database',async()=>{
 const f=await fixture();try{
  assert.equal(f.events.registered.length,1);const r=f.events.registered[0];assert.equal(r.id,'kith.editor');
  const [d]=await r.provider.provideMcpServerDefinitions();assert.equal(d.command,fs.realpathSync(process.execPath));assert.deepEqual(d.args,[path.join(base,'server/launch.cjs'),'mcp','--compact']);
  assert.equal(f.api.getSnapshot().complete,true);assert.equal(fs.existsSync(path.join(f.root,'.coord/state.db')),false);
  assert.match(f.events.output,/Watching only: no active Kith tasks/);assert.doesNotMatch(f.events.output,/Zero Conflicts/);
  assert.equal(f.events.output.includes('\u2014'),false,'Output must not contain em dashes');
  assert.match(f.events.output,/Background hooks: not installed/);
  assert.equal(f.events.commands.has('kith.installGlobal'),true);
 }finally{await f.close();}
});
test('VS Code registration honors full MCP profile setting when configured',async()=>{
 const f=await fixture({profile:'full'});try{
  const r=f.events.registered[0];
  const [d]=await r.provider.provideMcpServerDefinitions();
  assert.deepEqual(d.args,[path.join(base,'server/launch.cjs'),'mcp']);
 }finally{await f.close();}
});
test('Cursor uses its native API, never writes MCP files, and removes only its own registration',async()=>{
 const f=await fixture({cursor:true});try{
  assert.equal(f.events.registered[0].name,'kith-editor');assert.equal(fs.existsSync(path.join(f.root,'.cursor/mcp.json')),false);
  assert.equal(fs.existsSync(path.join(f.home,'.cursor/mcp.json')),false);
 }finally{await f.close();}
 assert.deepEqual(f.events.unregistered,['kith-editor']);
});
test('preserves commented/custom existing MCP configuration and avoids a duplicate server',async()=>{
 const f=await fixture({manual:true});try{
  assert.equal(f.events.registered.length,0);assert.match(f.api.getRegistration(),/Existing Kith configuration preserved/);
  const text=fs.readFileSync(path.join(f.root,'.vscode/mcp.json'),'utf8');assert.match(text,/preserve comment/);assert.match(text,/fixture-private/);assert.doesNotMatch(f.events.output,/fixture-private/);
 }finally{await f.close();}
 assert.deepEqual(f.events.unregistered,[]);
});
test('untrusted workspaces run no server or observation and missing Node never becomes a clean verdict',async()=>{
 for(const options of [{trusted:false},{badNode:true}]){const f=await fixture(options);try{assert.equal(f.events.registered.length,0);assert.equal(f.api.getSnapshot().complete,false);assert.equal(fs.existsSync(path.join(f.root,'.coord')),false);}finally{await f.close();}}
});
test('preserves workspace-file MCP entries and refuses registration over malformed configuration',async()=>{
 for(const options of [{workspaceConfig:true},{malformed:true}]){const f=await fixture(options);try{
  assert.equal(f.events.registered.length,0);
  assert.match(f.api.getRegistration(),options.malformed?/cannot be read/:/Existing Kith configuration preserved/);
  assert.doesNotMatch(f.events.output,/fixture-private/);
 }finally{await f.close();}}
});
test('reports real differing worktree copies and clears resolved observations',async()=>{
 const f=await fixture({overlap:true});try{
  assert.equal(f.api.getSnapshot().overlaps,1);assert.match(f.events.output,/Status unavailable or partial/);assert.match(f.events.output,/do not establish a merge conflict/);
  assert.match(f.api.getSnapshot().details,/Ownership unavailable/);
  for(const root of [f.root,f.events.peer])fs.writeFileSync(path.join(root,'work.mjs'),'export const base = true;\n');
  await f.api.refresh();assert.equal(f.api.getSnapshot().overlaps,0);
 }finally{await f.close();}
});
test('Fleet sidebar and Explorer badges surface live claims, symbol locks, conflicts, and hide expired state',async()=>{
 const f=await fixture();try{
  const cli=path.join(base,'server/cli/index.js');
  const start=JSON.parse(execFileSync(process.execPath,[cli,'--repo',f.root,'session','start','--agent','claude-auth','--client','claude','--owner-pid',String(process.pid)],{encoding:'utf8'}));
  const env={...process.env,KITH_AGENT_ID:'claude-auth',KITH_SESSION_TOKEN:start.sessionToken};
  execFileSync(process.execPath,[cli,'--repo',f.root,'lock','acquire','--scope','work.mjs,symbol:src/api.ts#handler'],{env,encoding:'utf8'});
  // Insert an expired lock and a conflict directly to verify offline filtering and conflict precedence.
  const {DatabaseSync}=require('node:sqlite');
  const db=new DatabaseSync(path.join(f.root,'.coord/state.db'));
  db.prepare("INSERT INTO locks (id,pattern,lock_type,mode,owner_agent_id,task_id,fencing_token,reason,acquired_at,expires_at) VALUES ('l-exp','stale.ts','file','exclusive','ghost',NULL,1,'old',1,1)").run();
  db.prepare("INSERT INTO conflicts (id,agent_a,agent_b,file_path,severity,details_json,detected_at) VALUES ('c-1','claude-auth','codex-billing','src/conflict.ts','high','{}',?)").run(Date.now());
  db.close();

  const fleet=await f.events.commands.get('kith.showFleet')();
  assert.equal(fleet.length,1);
  assert.equal(fleet[0].state,'ready');
  assert.equal(f.events.executed.some(e=>e.name==='kith.fleet.focus'),true);
  assert.equal(f.events.bar.command,'kith.showFleet');

  assert.equal(f.events.webviewProvider?.id,'kith.fleet');
  assert.equal(f.events.webviewProvider?.opts?.webviewOptions?.retainContextWhenHidden,true);

  let renderedHtml='';
  let messageHandler=null;
  const mockView={
   visible:true,
   webview:{
    options:{},
    set html(v){renderedHtml=v;},
    get html(){return renderedHtml;},
    postMessage:(m)=>{f.events.postedMessages.push(m);return Promise.resolve(true);},
    onDidReceiveMessage:(fn)=>{messageHandler=fn;return {dispose(){}};},
   },
   onDidChangeVisibility:()=>({dispose(){}}),
   onDidDispose:()=>({dispose(){}}),
  };
  f.events.webviewProvider.provider.resolveWebviewView(mockView);
  assert.match(renderedHtml,/Content-Security-Policy/);
  assert.match(renderedHtml,/default-src 'none'/);
  assert.equal(renderedHtml.includes('\u2014'),false,'Webview shell must not contain em dashes');
  assert.equal(renderedHtml.includes('\u2013'),false,'Webview shell must not contain en dashes');

  const payload=f.events.webviewProvider.provider.getPayload();
  assert.equal(payload.repos.length,1);
  const repo=payload.repos[0];
  assert.equal(repo.conflicts.length,1);
  assert.equal(repo.agents.length,1);
  assert.equal(repo.unownedClaims.length,0,'Expired locks must not appear in sidebar');
  assert.match(f.events.bar.text,/1 conflict/);

  const agent=repo.agents[0];
  assert.equal(agent.badge,'C1');
  assert.equal(agent.client,'Claude');
  assert.equal(agent.displayName,'Claude (auth)');
  assert.equal(agent.sessionState,'blocked');
  assert.equal(agent.stateLabel,'Blocked');
  assert.equal(agent.stateReason,'Conflict on conflict.ts');
  assert.equal(agent.claims.length,2);
  assert.equal(agent.claims[0].clickable,true);

  // Open file message opens valid repo files and blocks path traversal.
  await messageHandler({type:'openFile',repoRoot:f.root,pattern:'work.mjs'});
  assert.equal(f.events.executed.some(e=>e.name==='vscode.open'&&e.args[0]?.fsPath===path.join(f.root,'work.mjs')),true);
  const opensBefore=f.events.executed.filter(e=>e.name==='vscode.open').length;
  await messageHandler({type:'openFile',repoRoot:f.root,pattern:'../escape.txt'});
  assert.equal(f.events.executed.filter(e=>e.name==='vscode.open').length,opensBefore);

  // Run Audit and Doctor commands populate inline sidebar diagnostic panels.
  const audits=await f.events.commands.get('kith.runAudit')();
  assert.equal(audits.length,1);
  assert.match(f.events.output,/Kith audit/);
  assert.equal(f.events.webviewProvider.provider.getPayload().diagnostic?.kind,'audit');
  const doctors=await f.events.commands.get('kith.runDoctor')();
  assert.equal(doctors.length,1);
  assert.match(f.events.output,/Kith doctor/);
  assert.equal(f.events.webviewProvider.provider.getPayload().diagnostic?.kind,'doctor');

  const claimDec=f.events.decorationProvider.provideFileDecoration({scheme:'file',fsPath:path.join(f.root,'work.mjs')});
  assert.equal(claimDec?.badge,'C1');
  assert.equal(claimDec?.color?.id,'charts.blue');
  const symbolDec=f.events.decorationProvider.provideFileDecoration({scheme:'file',fsPath:path.join(f.root,'src/api.ts')});
  assert.equal(symbolDec?.badge,'C1');
  const conflictDec=f.events.decorationProvider.provideFileDecoration({scheme:'file',fsPath:path.join(f.root,'src/conflict.ts')});
  assert.equal(conflictDec?.badge,'!');
  assert.equal(conflictDec?.color?.id,'charts.red');
  const expiredDec=f.events.decorationProvider.provideFileDecoration({scheme:'file',fsPath:path.join(f.root,'stale.ts')});
  assert.equal(expiredDec,undefined,'Expired locks must not badge Explorer files');

  const firesBefore=f.events.decorationFires;
  f.setFleetDecorations(false);
  assert.ok(f.events.decorationFires>firesBefore,'Toggling kith.fleetDecorations must refresh decorations immediately');
  assert.equal(f.events.decorationProvider.provideFileDecoration({scheme:'file',fsPath:path.join(f.root,'work.mjs')}),undefined);

  // Confirmed conflict clear and agent session release update the sidebar state cleanly.
  await messageHandler({type:'clearConflicts',repoRoot:f.root});
  const afterClear=f.events.webviewProvider.provider.getPayload().repos[0];
  assert.equal(afterClear.conflicts.length,0);
  assert.equal(afterClear.agents[0].sessionState,'working');
  assert.equal(afterClear.agents[0].stateLabel,'Working');
  await messageHandler({type:'releaseAgent',repoRoot:f.root,agentId:agent.id,displayName:agent.displayName});
  assert.equal(f.events.webviewProvider.provider.getPayload().repos[0].agents.length,0);
 }finally{await f.close();}
});

test('Session states classify blocked, ready for review, working, and idle truthfully and sort blocked first',async()=>{
 const vscodeStub={Disposable:class{dispose(){}},EventEmitter:class{event=()=>{};fire(){};dispose(){}},ThemeColor:class{constructor(id){this.id=id;}},workspace:{getConfiguration:()=>({get:(_k,d)=>d})}};
 const load=Module._load;
 Module._load=function(request,...args){return request==='vscode'?vscodeStub:load.call(this,request,...args);};
 delete require.cache[require.resolve('../dist/extension.cjs')];
 let mod;
 try{mod=require('../dist/extension.cjs');}finally{Module._load=load;}

 const now=1_700_000_000_000;
 const quietTs=now-mod.ACTIVE_ACTIVITY_WINDOW_MS-60_000;
 const recentTs=now-90_000;
 const repoRoot='/tmp/kith-state-test';
 const snapshot={
  root:repoRoot,
  state:'ready',
  workflowMode:'worktrees',
  observedAt:now,
  agents:[
   {id:'codex-idle',client:'codex',status:'active',pid:101,last_heartbeat_at:quietTs,lease_expires_at:now+600_000},
   {id:'claude-working',client:'claude',status:'active',pid:102,last_heartbeat_at:recentTs,lease_expires_at:now+600_000},
   {id:'cursor-ready',client:'cursor',status:'active',pid:103,worktree_path:`${repoRoot}/.coord/worktrees/ui`,branch:'kith/ui',last_heartbeat_at:quietTs,lease_expires_at:now+600_000},
   {id:'gemini-conflict',client:'gemini',status:'active',pid:104,last_heartbeat_at:recentTs,lease_expires_at:now+600_000},
   {id:'claude-mergefail',client:'claude',status:'active',pid:105,branch:'kith/merge-fail',last_heartbeat_at:recentTs,lease_expires_at:now+600_000},
  ],
  presencePeers:[
   {sessionKey:'cursor:solo-recent',client:'cursor',pid:201,lastSeenAt:recentTs,recentFiles:['src/app.ts']},
   {sessionKey:'codex:solo-dirty',client:'codex',pid:202,lastSeenAt:quietTs,touchedFiles:['src/edit.ts']},
   {sessionKey:'gemini:solo-idle',client:'gemini',pid:203,lastSeenAt:quietTs},
  ],
  locks:[
   {owner_agent_id:'claude-working',pattern:'src/auth.ts',mode:'exclusive',expires_at:now+600_000},
  ],
  conflicts:[
   {agent_a:'gemini-conflict',agent_b:'other-agent',file_path:'src/router.ts',severity:'high'},
  ],
  mergeQueue:[
   {agent_id:'claude-mergefail',branch:'kith/merge-fail',status:'failed',diagnostics_output:'tests failed'},
  ],
  resources:[],
  tasks:[
   {id:'t-1',title:'Wire auth',status:'active',owner_agent_id:'claude-working'},
  ],
  worktrees:[
   {path:`${repoRoot}/.coord/worktrees/ui`,activity:'active',agentIds:['cursor-ready'],dirtyFiles:2,sharedDirtyPaths:0},
   {path:repoRoot,activity:'active',agentIds:['codex-idle'],dirtyFiles:0,sharedDirtyPaths:0},
  ],
 };

 const vm=mod.buildFleetViewModel(snapshot);
 assert.deepEqual(
  vm.agents.map(a=>[a.id,a.sessionState,a.stateLabel]),
  [
   ['gemini-conflict','blocked','Blocked'],
   ['claude-mergefail','blocked','Blocked'],
   ['cursor-ready','ready','Ready for review'],
   ['codex:solo-dirty','ready','Ready for review'],
   ['claude-working','working','Working'],
   ['cursor:solo-recent','working','Working'],
   ['codex-idle','idle','Idle'],
   ['gemini:solo-idle','idle','Idle'],
  ]
 );
 assert.equal(vm.agents[0].stateReason,'Conflict on router.ts');
 assert.equal(vm.agents[1].stateReason,'Merge check failed');
 assert.equal(vm.agents[2].stateReason,'2 changed files');
 // Visual badges stay tied to stable registration order even when blocked agents sort first.
 assert.equal(vm.agents.find(a=>a.id==='claude-working')?.badge,'C1');
 assert.equal(vm.agents.find(a=>a.id==='claude-mergefail')?.badge,'C2');

 // Direct helper edge cases.
 assert.equal(mod.deriveAgentSessionState({
  observedAt:now,lastSeenAt:null,conflicts:[],failedMerge:false,testingMerge:false,queuedMerge:false,
  hasBlockedTask:false,hasActiveTask:true,claimCount:0,touchedFileCount:0,dirtyFiles:null,dirtyRegistration:false,
 }).state,'working');
 assert.equal(mod.deriveAgentSessionState({
  observedAt:now,lastSeenAt:quietTs,conflicts:[],failedMerge:false,testingMerge:false,queuedMerge:false,
  hasBlockedTask:false,hasActiveTask:false,claimCount:1,touchedFileCount:0,dirtyFiles:null,dirtyRegistration:false,
 }).state,'ready');
 assert.equal(mod.deriveAgentSessionState({
  observedAt:now,lastSeenAt:quietTs,conflicts:[],failedMerge:false,testingMerge:false,queuedMerge:true,
  hasBlockedTask:false,hasActiveTask:false,claimCount:0,touchedFileCount:0,dirtyFiles:0,dirtyRegistration:false,
 }).reason,'Queued for merge');
 assert.equal(mod.deriveAgentSessionState({
  observedAt:now,lastSeenAt:recentTs,conflicts:[],failedMerge:false,testingMerge:true,queuedMerge:false,
  hasBlockedTask:false,hasActiveTask:false,claimCount:0,touchedFileCount:0,dirtyFiles:0,dirtyRegistration:false,
 }).reason,'Verifying merge');
 assert.equal(mod.deriveAgentSessionState({
  observedAt:now,lastSeenAt:recentTs,conflicts:[],failedMerge:false,testingMerge:false,queuedMerge:false,
  hasBlockedTask:true,hasActiveTask:false,claimCount:0,touchedFileCount:0,dirtyFiles:0,dirtyRegistration:false,
 }).state,'blocked');

 const html=mod.renderWebviewShell({
  trusted:true,
  hasWorkspace:true,
  mcpStatus:'Ready',
  setup:{claudeHooks:true,cursorHooks:true,autostart:false},
  repos:[vm],
  selectedRepo:repoRoot,
  diagnostic:null,
  updatedAt:now,
  busyAction:null,
 });
 assert.match(html,/state-badge/);
 assert.match(html,/state-blocked/);
 assert.match(html,/state-ready/);
 assert.match(html,/state-working/);
 assert.match(html,/state-idle/);
 assert.equal(html.includes('\u2014'),false,'Webview HTML must not contain em dashes');
 assert.equal(html.includes('\u2013'),false,'Webview HTML must not contain en dashes');
 assert.equal(html.includes('@keyframes'),false,'Webview styles must not use decorative pulse animations');
 assert.equal(html.includes('border-left:'),false,'Webview styles must not use left-border card stripes');
});

test('Failed merge queue entry surfaces blocked agent first and updates status bar',async()=>{
 const f=await fixture();try{
  const cli=path.join(base,'server/cli/index.js');
  execFileSync(process.execPath,[cli,'--repo',f.root,'session','start','--agent','claude-worker','--client','claude','--owner-pid',String(process.pid)],{encoding:'utf8'});
  execFileSync(process.execPath,[cli,'--repo',f.root,'session','start','--agent','codex-blocked','--client','codex','--owner-pid',String(process.pid)],{encoding:'utf8'});
  const {DatabaseSync}=require('node:sqlite');
  const db=new DatabaseSync(path.join(f.root,'.coord/state.db'));
  db.prepare("UPDATE agents SET branch = 'kith/codex-blocked' WHERE id = 'codex-blocked'").run();
  db.prepare("INSERT INTO merge_queue (id,agent_id,branch,worktree_path,status,fencing_token,diagnostics_output,created_at,updated_at) VALUES ('mq-1','codex-blocked','kith/codex-blocked',?,'failed',1,'vitest failed',?,?)").run(f.root,Date.now(),Date.now());
  db.close();

  await f.api.refresh();
  const repo=f.events.webviewProvider.provider.getPayload().repos[0];
  assert.equal(repo.agents.length,2);
  assert.equal(repo.agents[0].id,'codex-blocked');
  assert.equal(repo.agents[0].sessionState,'blocked');
  assert.equal(repo.agents[0].stateLabel,'Blocked');
  assert.equal(repo.agents[1].id,'claude-worker');
  assert.equal(repo.agents[1].sessionState,'working');
  assert.match(f.events.bar.text,/1 blocked/);
 }finally{await f.close();}
});
