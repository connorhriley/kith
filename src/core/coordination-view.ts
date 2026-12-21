import type { readCoordinationState } from './observation.js';

type State = ReturnType<typeof readCoordinationState>;

export interface CoordinationView {
  available: boolean;
  working: Array<{
    agentId: string;
    client: string;
    title: string;
    taskId: string;
    checkout: string;
    scopes: string[];
  }>;
  queued?: Array<{
    taskId: string;
    title: string;
    priority: number;
    dependsOn: string[];
    scopes: string[];
  }>;
  sessions: number;
  sessionKeys: string[];
  waiting: Array<{
    agentId: string;
    resource: string;
    holder: string | null;
    position: number;
  }>;
  using: Array<{
    agentId: string;
    resource: string;
    detail: string;
  }>;
  attention: Array<{
    message: string;
    nextStep: string;
  }>;
}

/** A presentation of current recorded coordination, never inferred file writers or a safety verdict. */
export function coordinationView(state: State): CoordinationView {
  const result: CoordinationView = {
    available: state.state !== 'unavailable' && !state.truncated,
    working: [],
    queued: [],
    sessions: 0,
    sessionKeys: [],
    waiting: [],
    using: [],
    attention: [],
  };

  if (!result.available) {
    result.attention.push({
      message: 'Coordination status unavailable',
      nextStep: 'Inspect kith status --offline; preserve saved work before recovery.',
    });
    return result;
  }

  const active = state.agents.filter(
    (agent) => agent.status === 'active' && agent.lease_expires_at > state.observedAt
  );
  const currentOwner = (id: unknown, token: unknown) => {
    const agent = active.find((row) => row.id === id);
    const epoch = state.sessionEpochs[String(id)];
    return agent && epoch !== undefined && Number(token) >= epoch ? agent : undefined;
  };

  result.sessions = active.length;
  result.sessionKeys = active.map((agent) => JSON.stringify([state.repository.commonGitDir, agent.id]));

  for (const task of state.tasks as Record<string, unknown>[]) {
    if (task.status === 'queued') {
      result.queued!.push({
        taskId: String(task.id),
        title: String(task.title),
        priority: Number(task.priority ?? 10),
        dependsOn: Array.isArray(task.depends_on) ? task.depends_on.map(String) : [],
        scopes: Array.isArray(task.scope_globs) ? task.scope_globs.map(String) : [],
      });
      continue;
    }

    const owner = currentOwner(task.owner_agent_id, task.fencing_token);
    if (!owner || task.status !== 'active') continue;

    const locks = state.locks.filter(
      (lock) =>
        (lock.task_id === task.id || lock.task_id === null) &&
        lock.owner_agent_id === owner.id &&
        Number(lock.expires_at) > state.observedAt &&
        Number(lock.fencing_token) >= state.sessionEpochs[owner.id]
    );
    result.working.push({
      agentId: owner.id,
      client: owner.client,
      title: String(task.title),
      taskId: String(task.id),
      checkout: owner.worktree_path ?? state.repository.root,
      scopes: locks.map((lock) => String(lock.pattern)),
    });
  }

  const liveResources = state.resources.filter(
    (res) => Number(res.expires_at) > state.observedAt && currentOwner(res.owner_agent_id, res.fencing_token)
  );
  for (const res of liveResources) {
    const isSupervised = state.commandGuards.some(
      (guard) => guard.mutex_name === res.name && guard.fencing_token === res.fencing_token
    );
    const detail =
      res.type === 'port'
        ? `Port ${res.value} reserved`
        : isSupervised
          ? 'Supervised command running'
          : 'Shared command resource reserved';
    result.using.push({
      agentId: String(res.owner_agent_id),
      resource: String(res.name),
      detail,
    });
  }

  const positions = new Map<string, number>();
  for (const waiter of state.mutexWaiters) {
    // Session epochs are exact on queue tickets; stale/replaced tickets cannot be current waits.
    const isCurrentWaiter =
      active.some((agent) => agent.id === waiter.owner_agent_id) &&
      state.sessionEpochs[String(waiter.owner_agent_id)] === waiter.session_epoch &&
      Number(waiter.expires_at) > state.observedAt;
    if (!isCurrentWaiter) continue;

    const name = String(waiter.mutex_name);
    const position = (positions.get(name) ?? 0) + 1;
    positions.set(name, position);

    const guard = state.commandGuards.find((row) => row.mutex_name === name);
    const holderResource = liveResources.find((row) => row.type === 'mutex' && row.name === name);
    result.waiting.push({
      agentId: String(waiter.owner_agent_id),
      resource: name,
      position,
      holder: guard
        ? String(guard.owner_agent_id)
        : String(holderResource?.owner_agent_id ?? '') || null,
    });
  }

  for (const guard of state.commandGuards) {
    const guardValid =
      active.some((agent) => agent.id === guard.owner_agent_id) &&
      state.sessionEpochs[String(guard.owner_agent_id)] === guard.session_epoch &&
      liveResources.some(
        (res) =>
          res.type === 'mutex' &&
          res.name === guard.mutex_name &&
          res.fencing_token === guard.fencing_token
      );
    if (!guardValid) {
      result.attention.push({
        message: `Command recovery needs review: ${guard.mutex_name}`,
        nextStep: 'Run kith recover; do not release its resource until shutdown is established.',
      });
    }
  }

  for (const merge of state.mergeQueue) {
    const agent = state.agents.find((row) => row.id === merge.agent_id);
    if (
      !agent ||
      agent.status === 'completed' ||
      Number(merge.fencing_token) < state.sessionEpochs[agent.id] ||
      agent.branch !== merge.branch ||
      agent.worktree_path !== merge.worktree_path
    ) {
      continue;
    }
    if (merge.status === 'failed') {
      result.attention.push({
        message: `Integration did not pass: ${agent.id}`,
        nextStep: 'Open its saved worktree, inspect the check failure and repair before retrying.',
      });
    }
  }

  return result;
}
