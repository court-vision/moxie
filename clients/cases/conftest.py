import os
from collections.abc import Callable, Generator
from typing import Any

import pytest

from clients import Player, Proxy, built

EVERY = ("python", "go", "rust")
NOT_YET: dict[str, set[str]] = {        # what a client can't do so far, by the `needs` mark of the cases about it
    "rust": {"called off"},             # a future that is dropped can't be told from an early return
}


def pytest_configure(config: pytest.Config) -> None:
    config.addinivalue_line("markers", "needs(what): the case is only for the clients that can do that")


def pytest_generate_tests(metafunc: pytest.Metafunc) -> None:
    if "program" in metafunc.fixturenames:
        needs = {mark.args[0] for mark in metafunc.definition.iter_markers("needs")}
        metafunc.parametrize("program", [one for one in EVERY if not needs & NOT_YET.get(one, set())], indirect=True, scope="session")


_programs: dict[str, list[str] | None] = {}


@pytest.fixture(scope="session")
def program(request: pytest.FixtureRequest, tmp_path_factory: pytest.TempPathFactory) -> list[str]:
    language: str = request.param
    if language not in _programs:
        _programs[language] = built(language, tmp_path_factory.mktemp(language))
    command = _programs[language]
    if command is None:
        assert not os.environ.get("CI"), f"CI has what the {language} client is built with"
        pytest.skip(f"nothing here builds the {language} client")
    return command


@pytest.fixture
def players(program: list[str]) -> Generator[Callable[[], Player]]:
    made: list[Player] = []

    def one() -> Player:
        made.append(Player(program))
        return made[-1]

    yield one
    for player in made:
        player.end()


@pytest.fixture
def player(players: Callable[[], Player]) -> Player:
    return players()


@pytest.fixture
def proxies() -> Generator[Callable[..., Proxy]]:
    made: list[Proxy] = []

    def one(**pace: Any) -> Proxy:
        made.append(Proxy(**pace))
        return made[-1]

    yield one
    for proxy in made:
        proxy.close()


@pytest.fixture
def proxy(proxies: Callable[..., Proxy]) -> Proxy:
    return proxies()
