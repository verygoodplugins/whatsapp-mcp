"""Signed media download URLs: signing, verification and the HTTP route."""

import tomllib
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

import httpx
import pytest

import main
import media_links

BASE = "https://wa.example/acct"


def test_media_links_ships_in_wheel():
    config = tomllib.loads((Path(__file__).parents[1] / "pyproject.toml").read_text())
    assert "media_links" in config["tool"]["setuptools"]["py-modules"]


@pytest.fixture
def store(tmp_path, monkeypatch):
    root = tmp_path / "store"
    (root / "123@s.whatsapp.net").mkdir(parents=True)
    (root / "123@s.whatsapp.net" / "doc 1.pdf").write_bytes(b"%PDF-bytes")
    (tmp_path / "secret.txt").write_text("outside the store")
    monkeypatch.setattr(main, "MESSAGES_DB_PATH", str(root / "messages.db"))
    monkeypatch.setenv("WHATSAPP_MEDIA_BASE_URL", BASE + "/")
    return root


def _split(url):
    parts = urlsplit(url)
    query = {k: v[0] for k, v in parse_qs(parts.query).items()}
    return parts, query


def test_no_url_without_base(store, monkeypatch):
    monkeypatch.delenv("WHATSAPP_MEDIA_BASE_URL")
    assert media_links.signed_url(str(store / "123@s.whatsapp.net" / "doc 1.pdf"), store) is None


def test_no_url_for_file_outside_store(store):
    assert media_links.signed_url(str(store.parent / "secret.txt"), store) is None


def test_signed_url_round_trips(store):
    url = media_links.signed_url(str(store / "123@s.whatsapp.net" / "doc 1.pdf"), store, now=1000)
    parts, query = _split(url)
    assert url.startswith(BASE + "/media/123%40s.whatsapp.net/doc%201.pdf?")
    assert query["expires"] == str(1000 + media_links.URL_TTL_SECONDS)
    target = media_links.resolve("123@s.whatsapp.net/doc 1.pdf", query["expires"], query["sig"], store, now=1000)
    assert target == (store / "123@s.whatsapp.net" / "doc 1.pdf").resolve()


def test_resolve_rejects_expired_tampered_and_escaping(store):
    url = media_links.signed_url(str(store / "123@s.whatsapp.net" / "doc 1.pdf"), store, now=1000)
    _, query = _split(url)
    rel = "123@s.whatsapp.net/doc 1.pdf"
    late = 1001 + media_links.URL_TTL_SECONDS
    assert media_links.resolve(rel, query["expires"], query["sig"], store, now=late) is None
    assert media_links.resolve(rel, str(int(query["expires"]) + 1), query["sig"], store, now=1000) is None
    assert media_links.resolve("123@s.whatsapp.net/other.pdf", query["expires"], query["sig"], store, now=1000) is None
    assert media_links.resolve(rel, "soon", query["sig"], store, now=1000) is None

    escaping = "../secret.txt"
    sig = media_links._signature(escaping, 5000)
    assert media_links.resolve(escaping, "5000", sig, store, now=1000) is None


@pytest.mark.parametrize("transport", ["http", "sse"])
async def test_download_media_returns_fetchable_url(store, monkeypatch, transport):
    monkeypatch.delenv("WHATSAPP_MCP_TRANSPORT", raising=False)
    file_path = str(store / "123@s.whatsapp.net" / "doc 1.pdf")
    monkeypatch.setattr(main, "whatsapp_download_media", lambda *_args: file_path)

    result = main.download_media("message-1", "123@s.whatsapp.net")

    assert result["file_path"] == file_path
    parts, _ = _split(result["url"])
    app = main.mcp.sse_app() if transport == "sse" else main.mcp.streamable_http_app()
    path = parts.path.removeprefix("/acct")
    async with httpx.AsyncClient(transport=httpx.ASGITransport(app=app), base_url="http://localhost") as client:
        response = await client.get(path + "?" + parts.query)
        assert response.status_code == 200
        assert response.content == b"%PDF-bytes"
        assert "no-store" in response.headers["cache-control"]
        assert (await client.get(path + "?expires=1&sig=x")).status_code == 404
        assert (await client.get(path + "?expires=9999999999&sig=é")).status_code == 404
        monkeypatch.delenv("WHATSAPP_MEDIA_BASE_URL")
        assert (await client.get(path + "?" + parts.query)).status_code == 404


def test_no_stdio_link(store, monkeypatch):
    monkeypatch.setattr(main, "transport", "stdio")
    monkeypatch.setattr(main, "whatsapp_download_media", lambda *_: str(store / "123@s.whatsapp.net" / "doc 1.pdf"))
    assert "url" not in main.download_media("message-1", "123@s.whatsapp.net")


def test_store_files_and_redirected_downloads_are_not_served(store):
    db = store / "messages.db"
    db.write_bytes(b"private")
    assert media_links.signed_url(str(db), store) is None
    rel = "123@s.whatsapp.net/doc 1.pdf"
    file = store / rel
    _, query = _split(media_links.signed_url(str(file), store))
    file.unlink()
    file.symlink_to(db)
    assert media_links.signed_url(str(file), store) is None
    assert media_links.resolve(rel, query["expires"], query["sig"], store) is None


def test_download_media_without_base_has_no_url(store, monkeypatch):
    monkeypatch.delenv("WHATSAPP_MEDIA_BASE_URL")
    file_path = str(store / "123@s.whatsapp.net" / "doc 1.pdf")
    monkeypatch.setattr(main, "whatsapp_download_media", lambda *_args: file_path)

    assert "url" not in main.download_media("message-1", "123@s.whatsapp.net")
