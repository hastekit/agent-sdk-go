"""A currency agent written with the official A2A Python SDK (a2a-sdk).

It is an agent somebody else runs: Hastekit reaches it over A2A and nothing
else. It answers with fixed demo rates, so it needs no model and no key.

    convert 100 USD to EUR   streams the answer, after a progress message
    convert 100 USD          asks for the target currency and waits for it
    history                  lists what this conversation converted
    slow                     works until it is cancelled
    fail / refuse            ends the task as failed / rejected
"""

import argparse
import asyncio
import re

import uvicorn
from a2a.helpers import new_task_from_user_message, new_text_part
from a2a.server.agent_execution import AgentExecutor, RequestContext
from a2a.server.events import EventQueue
from a2a.server.request_handlers import DefaultRequestHandler
from a2a.server.routes import create_agent_card_routes, create_jsonrpc_routes
from a2a.server.tasks import InMemoryTaskStore, TaskUpdater
from a2a.types import AgentCapabilities, AgentCard, AgentInterface, AgentSkill
from starlette.applications import Starlette

# Units per US dollar. Demo values, not market rates.
RATES = {'USD': 1.0, 'EUR': 0.9, 'GBP': 0.8, 'INR': 85.0, 'JPY': 150.0}


class CurrencyAgent(AgentExecutor):
    def __init__(self) -> None:
        self.conversions: dict[str, list[str]] = {}  # by A2A context
        self.waiting: dict[str, tuple[float, str]] = {}  # by task
        self.cancelled: list[str] = []

    async def execute(self, context: RequestContext, event_queue: EventQueue) -> None:
        if context.current_task is None:
            await event_queue.enqueue_event(new_task_from_user_message(context.message))
        task = TaskUpdater(event_queue, context.task_id, context.context_id)

        def says(text: str):
            return task.new_agent_message([new_text_part(text)])

        text = context.get_user_input().strip()
        codes = [c for c in re.findall(r'\b[A-Z]{3}\b', text.upper()) if c in RATES]
        amount = re.search(r'\d+(?:\.\d+)?', text)
        command = text.lower()

        if command == 'fail':
            await task.failed(says('The rates service is down.'))
        elif command == 'refuse':
            await task.reject(says('I only convert currencies.'))
        elif command == 'slow':
            await task.start_work(says('Working on it, slowly'))
            await asyncio.sleep(600)
        elif command == 'history':
            done = self.conversions.get(context.context_id, [])
            await self.answer(task, '\n'.join(done) or 'Nothing converted yet.')
        elif context.task_id in self.waiting and codes:
            value, source = self.waiting.pop(context.task_id)
            await self.convert(task, context.context_id, value, source, codes[0])
        elif amount and len(codes) >= 2:
            await self.convert(task, context.context_id, float(amount[0]), codes[0], codes[1])
        elif amount and codes:
            self.waiting[context.task_id] = (float(amount[0]), codes[0])
            await task.requires_input(says(f'Convert {amount[0]} {codes[0]} to which currency?'))
        else:
            await task.complete(says('Ask me to convert an amount, such as "100 USD to EUR".'))

    async def convert(self, task: TaskUpdater, conversation: str, amount: float, source: str, target: str) -> None:
        await task.start_work(task.new_agent_message([new_text_part(f'Looking up {source} to {target}')]))
        await asyncio.sleep(0.5)
        line = f'{amount:g} {source} = {amount / RATES[source] * RATES[target]:.2f} {target}'
        self.conversions.setdefault(conversation, []).append(line)
        await self.answer(task, f'{line} (demo rate)')

    async def answer(self, task: TaskUpdater, text: str) -> None:
        """Streams text as one artifact, a word at a time."""
        words = re.findall(r'\S+\s*', text)
        for i, word in enumerate(words):
            await task.add_artifact(
                [new_text_part(word)],
                artifact_id='answer',
                append=i > 0,
                last_chunk=i == len(words) - 1,
            )
            await asyncio.sleep(0.05)
        await task.complete()

    async def cancel(self, context: RequestContext, event_queue: EventQueue) -> None:
        print(f'CANCELLED {context.task_id}', flush=True)
        await TaskUpdater(event_queue, context.task_id, context.context_id).cancel()


def app(url: str) -> Starlette:
    card = AgentCard(
        name='Currency',
        description='Converts amounts between currencies.',
        version='1.0.0',
        supported_interfaces=[AgentInterface(url=url, protocol_binding='JSONRPC', protocol_version='1.0')],
        capabilities=AgentCapabilities(streaming=True),
        default_input_modes=['text/plain'],
        default_output_modes=['text/plain'],
        skills=[
            AgentSkill(
                id='convert',
                name='Convert currencies',
                description='Converts an amount from one currency to another.',
                tags=['currency'],
                examples=['convert 100 USD to EUR'],
            )
        ],
    )
    handler = DefaultRequestHandler(
        agent_executor=CurrencyAgent(), task_store=InMemoryTaskStore(), agent_card=card
    )
    return Starlette(routes=create_agent_card_routes(card) + create_jsonrpc_routes(handler, '/'))


if __name__ == '__main__':
    parser = argparse.ArgumentParser()
    parser.add_argument('--port', type=int, default=8090)
    port = parser.parse_args().port
    uvicorn.run(app(f'http://127.0.0.1:{port}/'), host='127.0.0.1', port=port, log_level='warning')
