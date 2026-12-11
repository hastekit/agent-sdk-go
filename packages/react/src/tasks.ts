import { useEffect, useState } from "react";
import { ChatController } from "./controller.js";
import type {
  BackgroundTask,
  ChatSnapshot,
  ChatTransport,
  Message,
} from "./types.js";

// One progress report from a background task.
export interface TaskProgress {
  sequence: number;
  progress: number;
  total?: number;
  message?: string;
}

// What a background task has shown so far: a sub-agent's transcript, or the
// progress any other task reported.
export interface BackgroundTaskActivity {
  messages: Message[];
  progress: TaskProgress[];
  // The followed stream is live: the sub-agent is running, or the task's
  // progress stream is still open.
  isRunning: boolean;
  loading: boolean;
  error: Error | null;
}

export interface FollowTaskOptions {
  agent: string;
  transport: ChatTransport;
  // The thread that started the task.
  threadId: string;
  task: BackgroundTask;
  // The conversation group, as the chat uses it, so a sub-agent run that
  // starts later is still noticed.
  groupId?: string;
}

const idle: BackgroundTaskActivity = {
  messages: [],
  progress: [],
  isRunning: false,
  loading: false,
  error: null,
};

// Follow one background task until the returned function is called.
export function followBackgroundTask(
  options: FollowTaskOptions,
  onChange: (activity: BackgroundTaskActivity) => void,
): () => void {
  return options.task.agentThreadId
    ? followAgentThread(options, options.task.agentThreadId, onChange)
    : followProgress(options, onChange);
}

// A sub-agent's thread is followed like a conversation of its own, read-only.
function followAgentThread(
  options: FollowTaskOptions,
  thread: string,
  onChange: (activity: BackgroundTaskActivity) => void,
): () => void {
  const controller = new ChatController({
    agent: options.agent,
    groupId: options.groupId,
    initialThreadId: thread,
    transport: {
      ...options.transport,
      routines: undefined,
      mcp: undefined,
      listSkills: undefined,
      listThreads: async () => ({ threads: [], supported: false }),
    },
  });
  const publish = (s: ChatSnapshot) =>
    onChange({
      ...idle,
      messages: s.messages,
      isRunning: s.isRunning,
      loading: s.loadingMessages,
      error: s.error,
    });
  const unsubscribe = controller.subscribe(() =>
    publish(controller.getSnapshot()),
  );
  const unmount = controller.mount();
  publish(controller.getSnapshot());
  return () => {
    unsubscribe();
    unmount();
  };
}

// Any other task is followed through the progress it reports.
function followProgress(
  options: FollowTaskOptions,
  onChange: (activity: BackgroundTaskActivity) => void,
): () => void {
  const { transport, agent, threadId, task } = options;
  if (!transport.streamTask) {
    onChange(idle);
    return () => {};
  }
  const abort = new AbortController();
  const bySequence = new Map<number, TaskProgress>();
  let activity: BackgroundTaskActivity = {
    ...idle,
    isRunning: true,
    loading: true,
  };
  const emit = (patch: Partial<BackgroundTaskActivity>) => {
    if (abort.signal.aborted) return;
    activity = { ...activity, ...patch };
    onChange(activity);
  };
  emit({});
  void (async () => {
    try {
      for await (const event of transport.streamTask!(
        agent,
        threadId,
        task.taskId,
        abort.signal,
      )) {
        if (event.type !== "CUSTOM" || event.name !== "hastekit.tool_progress")
          continue;
        const value = (event.value ?? {}) as Record<string, unknown>;
        const sequence = Number(value.sequence ?? bySequence.size + 1);
        bySequence.set(sequence, {
          sequence,
          progress: Number(value.progress ?? 0),
          total: typeof value.total === "number" ? value.total : undefined,
          message:
            typeof value.message === "string" && value.message
              ? value.message
              : undefined,
        });
        emit({
          loading: false,
          progress: [...bySequence.values()].sort(
            (a, b) => a.sequence - b.sequence,
          ),
        });
      }
      emit({ isRunning: false, loading: false });
    } catch (error) {
      emit({
        isRunning: false,
        loading: false,
        error: error instanceof Error ? error : new Error(String(error)),
      });
    }
  })();
  return () => abort.abort();
}

// Follow a background task while `options` is set; null stops following.
export function useBackgroundTask(
  options: FollowTaskOptions | null,
): BackgroundTaskActivity {
  const [activity, setActivity] = useState<BackgroundTaskActivity>(idle);
  const task = options?.task;
  useEffect(() => {
    if (!options) {
      setActivity(idle);
      return;
    }
    return followBackgroundTask(options, setActivity);
    // Follow again only when what is being followed changes.
  }, [
    options?.agent,
    options?.transport,
    options?.threadId,
    options?.groupId,
    task?.taskId,
    task?.agentThreadId,
  ]);
  return activity;
}
