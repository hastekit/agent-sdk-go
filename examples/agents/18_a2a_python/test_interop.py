"""Runs the example's three agents and checks each way they reach one another.

    python test_interop.py

It starts everything itself, on free ports, with no model and no key.
"""

import asyncio
import json
import os
import socket
import subprocess
import sys
import tempfile
import time
import unittest
import uuid
from pathlib import Path

import httpx
from a2a.client import create_client
from a2a.helpers import get_artifact_text, get_message_text
from a2a.types import CancelTaskRequest, GetTaskRequest, TaskState

from trip_agent import ask

HERE = Path(__file__).parent


def free_port() -> int:
    with socket.socket() as s:
        s.bind(('127.0.0.1', 0))
        return s.getsockname()[1]


class Interop(unittest.IsolatedAsyncioTestCase):
    @classmethod
    def setUpClass(cls) -> None:
        cls.dir = tempfile.TemporaryDirectory()
        cls.addClassCleanup(cls.dir.cleanup)
        server = os.path.join(cls.dir.name, 'server')
        subprocess.run(['go', 'build', '-o', server, '.'], cwd=HERE, check=True)

        currency, hastekit, trip = free_port(), free_port(), free_port()
        cls.agui = f'http://127.0.0.1:{hastekit}/api/agui'
        cls.trip = f'http://127.0.0.1:{trip}'
        cls.log = Path(cls.dir.name, 'currency.log')
        with cls.log.open('w') as log:
            cls.start([sys.executable, 'currency_agent.py', '--port', str(currency)], currency, stdout=log)
        cls.start([server, '-scripted', '-addr', f'127.0.0.1:{hastekit}', '-currency', f'http://127.0.0.1:{currency}'], hastekit)
        cls.start([sys.executable, 'trip_agent.py', '--serve', '--port', str(trip), '--url', f'{cls.agui}/a2a/Assistant'], trip)

    @classmethod
    def start(cls, command: list[str], port: int, **kwargs) -> None:
        process = subprocess.Popen(command, cwd=HERE, **kwargs)
        cls.addClassCleanup(process.wait)
        cls.addClassCleanup(process.terminate)
        for _ in range(100):
            with socket.socket() as s:
                if s.connect_ex(('127.0.0.1', port)) == 0:
                    return
            time.sleep(0.1)
        raise RuntimeError(f'{command} did not start')

    async def chat(self, agent: str, thread: str, text: str) -> list[dict]:
        """One turn over AG-UI, as the React app takes it."""
        body = {
            'threadId': thread, 'runId': str(uuid.uuid4()), 'state': {}, 'tools': [], 'context': [], 'forwardedProps': {},
            'messages': [{'id': str(uuid.uuid4()), 'role': 'user', 'content': text}],
        }  # fmt: skip
        events = []
        async with httpx.AsyncClient(timeout=30) as http:
            async with http.stream('POST', f'{self.agui}/agents/{agent}/run', json=body) as response:
                response.raise_for_status()
                async for line in response.aiter_lines():
                    if line.startswith('data:'):
                        events.append(json.loads(line[5:]))
        return events

    @staticmethod
    def replies(events: list[dict]) -> str:
        own = {e['messageId'] for e in events if e['type'] == 'TEXT_MESSAGE_START' and e['role'] == 'assistant'}
        return ''.join(e['delta'] for e in events if e['type'] == 'TEXT_MESSAGE_CONTENT' and e['messageId'] in own)

    async def say(self, url: str, text: str, context: str) -> tuple[int, str]:
        """One message over A2A: the state it ended in, and the answer."""
        async with await create_client(url) as client:
            task_id = ''
            async for event in ask(client, text, context):
                task_id = task_id or event.task.id
            task = await client.get_task(GetTaskRequest(id=task_id))
        answer = ''.join(get_artifact_text(a, '') for a in task.artifacts)
        return task.status.state, answer or get_message_text(task.status.message)

    async def cancelled(self, before: int) -> None:
        for _ in range(50):
            if self.log.read_text().count('CANCELLED') > before:
                return
            await asyncio.sleep(0.1)
        self.fail('the currency agent was not told to stop')

    # The Python agent as a regular agent, over AG-UI.

    async def test_remote_agent_streams_its_answer(self) -> None:
        events = await self.chat('Currency', str(uuid.uuid4()), 'convert 100 USD to EUR')
        self.assertEqual(self.replies(events), '100 USD = 90.00 EUR (demo rate)')
        self.assertGreater(sum(e['type'] == 'TEXT_MESSAGE_CONTENT' for e in events), 3)
        self.assertEqual(events[-1]['type'], 'RUN_FINISHED')

    async def test_remote_agent_keeps_each_thread_apart(self) -> None:
        one, other = str(uuid.uuid4()), str(uuid.uuid4())
        self.assertEqual(self.replies(await self.chat('Currency', one, 'convert 50 GBP')), 'Convert 50 GBP to which currency?')
        self.assertIn('Ask me to convert', self.replies(await self.chat('Currency', other, 'INR')))
        self.assertEqual(self.replies(await self.chat('Currency', one, 'INR')), '50 GBP = 5312.50 INR (demo rate)')
        self.assertEqual(self.replies(await self.chat('Currency', one, 'history')), '50 GBP = 5312.50 INR')
        self.assertEqual(self.replies(await self.chat('Currency', other, 'history')), 'Nothing converted yet.')

    async def test_remote_agent_refuses_and_fails(self) -> None:
        thread = str(uuid.uuid4())
        for command, reason in {'refuse': 'I only convert currencies.', 'fail': 'The rates service is down.'}.items():
            events = await self.chat('Currency', thread, command)
            self.assertIn(reason, self.replies(events))
            self.assertEqual(events[-1]['type'], 'RUN_FINISHED')

    async def test_stop_reaches_the_remote_agent(self) -> None:
        for agent in ('Currency', 'Assistant'):  # itself, and as a sub-agent
            with self.subTest(agent):
                before, thread = self.log.read_text().count('CANCELLED'), str(uuid.uuid4())
                run = asyncio.create_task(self.chat(agent, thread, 'slow'))
                await asyncio.sleep(1)
                async with httpx.AsyncClient() as http:
                    await http.post(f'{self.agui}/agents/{agent}/stop', json={'threadId': thread})
                self.assertEqual((await run)[-1]['type'], 'RUN_FINISHED')
                await self.cancelled(before)

    async def test_message_mid_run_joins_the_run(self) -> None:
        answers = {
            'Currency': '100 USD = 90.00 EUR (demo rate)1 USD = 0.80 GBP (demo rate)',
            'Assistant': 'The currency agent says: 1 USD = 0.80 GBP (demo rate)',
        }
        for agent, answer in answers.items():
            with self.subTest(agent):
                thread = str(uuid.uuid4())
                run = asyncio.create_task(self.chat(agent, thread, 'convert 100 USD to EUR'))
                await asyncio.sleep(0.4)
                self.assertEqual(await self.chat(agent, thread, 'convert 1 USD to GBP'), [])
                self.assertEqual(self.replies(await run), answer)

    # The Python agent as a sub-agent.

    async def test_sub_agent_answers_and_asks(self) -> None:
        thread = str(uuid.uuid4())
        self.assertIn('Convert 7 USD to which currency?', self.replies(await self.chat('Assistant', thread, 'convert 7 USD')))
        self.assertEqual(self.replies(await self.chat('Assistant', thread, 'GBP')), 'The currency agent says: 7 USD = 5.60 GBP (demo rate)')

    # Our agents, called from outside.

    async def test_external_agent_calls_ours(self) -> None:
        context = str(uuid.uuid4())
        url = f'{self.agui}/a2a/Assistant'
        self.assertIn('which currency?', (await self.say(url, 'convert 5 USD', context))[1])
        state, answer = await self.say(url, 'EUR', context)
        self.assertEqual((state, answer), (TaskState.TASK_STATE_COMPLETED, 'The currency agent says: 5 USD = 4.50 EUR (demo rate)'))

    async def test_external_agent_steers_our_running_task(self) -> None:
        context = str(uuid.uuid4())
        async with await create_client(f'{self.agui}/a2a/Assistant') as client:
            task_ids = set()

            async def follow(text: str, task_id: str = '') -> None:
                async for event in ask(client, text, context, task_id):
                    if event.HasField('task'):
                        task_ids.add(event.task.id)

            first = asyncio.create_task(follow('convert 100 USD to EUR'))
            await asyncio.sleep(0.4)
            (task_id,) = task_ids
            await follow('convert 1 USD to GBP', task_id)
            await first
            self.assertEqual(task_ids, {task_id})
            task = await client.get_task(GetTaskRequest(id=task_id))
        self.assertEqual(task.status.state, TaskState.TASK_STATE_COMPLETED)
        self.assertIn('1 USD = 0.80 GBP', ''.join(get_artifact_text(a, '') for a in task.artifacts))

    async def test_overlapping_messages_take_turns(self) -> None:
        url, context = f'{self.agui}/a2a/Currency', str(uuid.uuid4())
        first = asyncio.create_task(self.say(url, 'convert 100 USD to EUR', context))
        await asyncio.sleep(0.3)
        second = await self.say(url, 'convert 1 USD to GBP', context)
        self.assertEqual((await first)[1], '100 USD = 90.00 EUR (demo rate)')
        self.assertEqual(second[1], '1 USD = 0.80 GBP (demo rate)')

    async def test_chain_of_three_agents(self) -> None:
        # Python trip agent, Go assistant, Python currency agent.
        state, answer = await self.say(self.trip, 'convert 10 USD to JPY', str(uuid.uuid4()))
        self.assertEqual((state, answer), (TaskState.TASK_STATE_COMPLETED, 'The currency agent says: 10 USD = 1500.00 JPY (demo rate)'))

    async def test_cancel_reaches_the_end_of_the_chain(self) -> None:
        before = self.log.read_text().count('CANCELLED')
        async with await create_client(self.trip) as client:
            task_id = ''

            async def follow() -> None:
                nonlocal task_id
                async for event in ask(client, 'slow', str(uuid.uuid4())):
                    task_id = task_id or event.task.id

            following = asyncio.create_task(follow())
            await asyncio.sleep(1.5)
            task = await client.cancel_task(CancelTaskRequest(id=task_id))
            self.assertEqual(task.status.state, TaskState.TASK_STATE_CANCELED)
            await following
        await self.cancelled(before)


if __name__ == '__main__':
    unittest.main()
