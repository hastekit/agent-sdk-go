"""An agent outside Hastekit that calls a Hastekit agent over A2A.

Everything here is the official A2A Python SDK (a2a-sdk): it knows the Hastekit
agent only by its card. Run it once, or serve it as an A2A agent of its own:

    python trip_agent.py 'convert 100 USD to EUR'
    python trip_agent.py --serve --port 8091
"""

import argparse
import asyncio
from collections.abc import AsyncIterator

import uvicorn
from a2a.client import Client, create_client
from a2a.helpers import get_message_text, new_task_from_user_message, new_text_message, new_text_part
from a2a.server.agent_execution import AgentExecutor, RequestContext
from a2a.server.events import EventQueue
from a2a.server.request_handlers import DefaultRequestHandler
from a2a.server.routes import create_agent_card_routes, create_jsonrpc_routes
from a2a.server.tasks import InMemoryTaskStore, TaskUpdater
from a2a.types import (
    AgentCapabilities,
    AgentCard,
    AgentInterface,
    AgentSkill,
    CancelTaskRequest,
    Role,
    SendMessageRequest,
    StreamResponse,
    TaskState,
)
from starlette.applications import Starlette

HASTEKIT_AGENT = 'http://127.0.0.1:8087/api/agui/a2a/Assistant'


async def ask(client: Client, text: str, context_id: str, task_id: str = '') -> AsyncIterator[StreamResponse]:
    """Sends text to the Hastekit agent, in the conversation context_id names.

    With the task_id of a task still working, it joins that task.
    """
    message = new_text_message(text, context_id=context_id, task_id=task_id or None, role=Role.ROLE_USER)
    async for event in client.send_message(SendMessageRequest(message=message)):
        yield event


class TripAgent(AgentExecutor):
    """Passes money questions to the Hastekit agent and its answer back."""

    def __init__(self, url: str) -> None:
        self.url = url
        self.client: Client | None = None
        self.asked: dict[str, str] = {}  # the Hastekit task behind each of ours

    async def execute(self, context: RequestContext, event_queue: EventQueue) -> None:
        if context.current_task is None:
            await event_queue.enqueue_event(new_task_from_user_message(context.message))
        task = TaskUpdater(event_queue, context.task_id, context.context_id)
        await task.start_work(task.new_agent_message([new_text_part('Asking the Hastekit assistant')]))
        self.client = self.client or await create_client(self.url)

        # A streamed answer is replaced at the end by the whole of it, so each
        # event is passed on with the append flag it came with.
        async for event in ask(self.client, context.get_user_input(), context.context_id):
            if event.HasField('task'):
                self.asked[context.task_id] = event.task.id
            elif event.HasField('artifact_update'):
                update = event.artifact_update
                await task.add_artifact(list(update.artifact.parts), artifact_id='answer', append=update.append)
            elif event.HasField('status_update'):
                status = event.status_update.status
                if status.state == TaskState.TASK_STATE_COMPLETED:
                    await task.complete()
                elif status.state == TaskState.TASK_STATE_FAILED:
                    await task.failed(task.new_agent_message(list(status.message.parts)))
                # A cancelled one was cancelled from here: see cancel.

    async def cancel(self, context: RequestContext, event_queue: EventQueue) -> None:
        if asked := self.asked.get(context.task_id):
            await self.client.cancel_task(CancelTaskRequest(id=asked))
        await TaskUpdater(event_queue, context.task_id, context.context_id).cancel()


def app(url: str, hastekit: str) -> Starlette:
    card = AgentCard(
        name='Trip',
        description='Plans trips, with help from a Hastekit agent.',
        version='1.0.0',
        supported_interfaces=[AgentInterface(url=url, protocol_binding='JSONRPC', protocol_version='1.0')],
        capabilities=AgentCapabilities(streaming=True),
        default_input_modes=['text/plain'],
        default_output_modes=['text/plain'],
        skills=[AgentSkill(id='plan', name='Plan', description='Plans trips.', tags=['travel'])],
    )
    handler = DefaultRequestHandler(
        agent_executor=TripAgent(hastekit), task_store=InMemoryTaskStore(), agent_card=card
    )
    return Starlette(routes=create_agent_card_routes(card) + create_jsonrpc_routes(handler, '/'))


async def once(url: str, text: str) -> None:
    async with await create_client(url) as client:
        async for event in ask(client, text, 'trip-agent-cli'):
            if event.HasField('artifact_update'):
                update = event.artifact_update
                print('append ' if update.append else 'answer ', ''.join(p.text for p in update.artifact.parts))
            elif event.HasField('status_update'):
                status = event.status_update.status
                print(TaskState.Name(status.state), get_message_text(status.message))


if __name__ == '__main__':
    parser = argparse.ArgumentParser()
    parser.add_argument('message', nargs='?', default='convert 100 USD to EUR')
    parser.add_argument('--url', default=HASTEKIT_AGENT, help="the Hastekit agent's A2A URL")
    parser.add_argument('--serve', action='store_true')
    parser.add_argument('--port', type=int, default=8091)
    args = parser.parse_args()
    if args.serve:
        uvicorn.run(app(f'http://127.0.0.1:{args.port}/', args.url), host='127.0.0.1', port=args.port, log_level='warning')
    else:
        asyncio.run(once(args.url, args.message))
