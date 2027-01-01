"""search_contacts returns people, most recently active first.

whatsmeow stores one person under a phone JID and again under an opaque LID, and
its contact table also holds every member of every shared group. Returned as-is,
one friend looks like two people and strangers crowd out the chat from today.
"""

import sqlite3

import pytest

import whatsapp

OURS = "15550000000@s.whatsapp.net"


@pytest.fixture
def store(tmp_path, monkeypatch):
    """Two empty stores plus helpers that add a chat, a contact or a LID mapping."""
    messages = tmp_path / "messages.db"
    contacts = tmp_path / "whatsapp.db"
    with sqlite3.connect(messages) as conn:
        conn.execute("CREATE TABLE chats (jid TEXT PRIMARY KEY, name TEXT, last_message_time TIMESTAMP)")
    with sqlite3.connect(contacts) as conn:
        conn.executescript(
            """
            CREATE TABLE whatsmeow_contacts (
                our_jid TEXT, their_jid TEXT, first_name TEXT, full_name TEXT, push_name TEXT, business_name TEXT,
                PRIMARY KEY (our_jid, their_jid)
            );
            CREATE TABLE whatsmeow_lid_map (lid TEXT PRIMARY KEY, pn TEXT UNIQUE NOT NULL);
            """
        )
    monkeypatch.setattr(whatsapp, "MESSAGES_DB_PATH", str(messages))
    monkeypatch.setattr(whatsapp, "WHATSMEOW_DB_PATH", str(contacts))

    class Store:
        def chat(self, jid, name, last):
            with sqlite3.connect(messages) as conn:
                conn.execute("INSERT INTO chats VALUES (?, ?, ?)", (jid, name, last))

        def contact(self, jid, full=None, push=None):
            with sqlite3.connect(contacts) as conn:
                conn.execute("INSERT INTO whatsmeow_contacts VALUES (?, ?, NULL, ?, ?, NULL)", (OURS, jid, full, push))

        def lid(self, lid, phone):
            with sqlite3.connect(contacts) as conn:
                conn.execute("INSERT INTO whatsmeow_lid_map VALUES (?, ?)", (lid, phone))

    return Store()


def names(query):
    return [contact["name"] for contact in whatsapp.search_contacts(query)]


def test_one_person_under_phone_and_lid_is_one_result(store):
    store.chat("15551110001@s.whatsapp.net", "DANA MARIE", "2026-12-31 21:09:49+01:00")
    store.contact("15551110001@s.whatsapp.net", full="DANA MARIE", push="Dana")
    store.contact("900000000000001@lid", push="Dana")
    store.lid("900000000000001", "15551110001")

    assert whatsapp.search_contacts("dana") == [
        {
            "phone_number": "15551110001",
            "name": "DANA MARIE",
            "jid": "15551110001@s.whatsapp.net",
            "last_active": "2026-12-31T21:09:49+01:00",
        }
    ]


def test_a_match_on_the_lid_row_reports_the_saved_name_and_phone(store):
    # Only the push name on the LID row matches; the person is saved as "Mum".
    store.contact("15551110001@s.whatsapp.net", full="Mum")
    store.contact("900000000000001@lid", push="Dana")
    store.lid("900000000000001", "15551110001")

    [contact] = whatsapp.search_contacts("dana")

    assert contact["jid"] == "15551110001@s.whatsapp.net"
    assert contact["name"] == "Mum"


def test_an_unmapped_lid_keeps_its_jid_and_claims_no_phone_number(store):
    store.contact("900000000000001@lid", push="Dana")

    [contact] = whatsapp.search_contacts("dana")

    assert contact["jid"] == "900000000000001@lid"
    assert contact["phone_number"] is None


def test_most_recent_chat_first_and_never_chatted_last(store):
    store.contact("15551110001@s.whatsapp.net", full="Dana Aaron")
    store.chat("15551110002@s.whatsapp.net", "Dana Old", "2024-01-01 10:00:00+00:00")
    store.chat("15551110003@s.whatsapp.net", "Dana Recent", "2026-12-31 10:00:00+00:00")

    assert names("dana") == ["Dana Recent", "Dana Old", "Dana Aaron"]
    assert whatsapp.search_contacts("dana")[-1]["last_active"] is None


def test_recency_compares_instants_not_text(store):
    # Stored with the offset in force at the time: 09:30+02:00 is before 09:00+01:00.
    store.chat("15551110001@s.whatsapp.net", "Dana Earlier", "2026-10-25 09:30:00+02:00")
    store.chat("15551110002@s.whatsapp.net", "Dana Later", "2026-10-25 09:00:00+01:00")

    assert names("dana") == ["Dana Later", "Dana Earlier"]


def test_activity_on_the_lid_chat_counts_for_the_person(store):
    store.contact("15551110001@s.whatsapp.net", full="Dana Lid")
    store.chat("900000000000001@lid", "Dana Lid", "2026-12-31 10:00:00+00:00")
    store.lid("900000000000001", "15551110001")
    store.chat("15551110002@s.whatsapp.net", "Dana Phone", "2026-12-30 10:00:00+00:00")

    assert names("dana") == ["Dana Lid", "Dana Phone"]


def test_jid_is_the_one_the_chat_is_stored_under(store):
    # get_chat and list_messages match the stored JID exactly.
    store.contact("15551110001@s.whatsapp.net", full="Dana")
    store.chat("900000000000001@lid", "Dana", "2026-12-31 10:00:00+00:00")
    store.lid("900000000000001", "15551110001")

    [contact] = whatsapp.search_contacts("dana")

    assert contact["jid"] == "900000000000001@lid"
    assert contact["phone_number"] == "15551110001"


def test_jid_opens_a_stored_chat_that_has_no_activity(store):
    # The bridge can store a chat's name before any message in it.
    store.contact("15551110001@s.whatsapp.net", full="Dana")
    store.chat("900000000000001@lid", "Dana", None)
    store.lid("900000000000001", "15551110001")

    [contact] = whatsapp.search_contacts("dana")

    assert contact["jid"] == "900000000000001@lid"
    assert contact["last_active"] is None


def test_zeros_in_part_of_a_number_are_kept(store):
    store.contact("15551110000@s.whatsapp.net", full="Zeros")
    store.contact("15552223331@s.whatsapp.net", full="Other")

    assert names("0000") == ["Zeros"]
    assert names("0001") == []


def test_a_complete_number_beats_a_longer_one_that_contains_it(store):
    store.contact("15551110001@s.whatsapp.net", full="Exact")
    store.chat("4915551110001@s.whatsapp.net", "Longer", "2026-12-31 10:00:00+00:00")

    assert names("+1 555 111 0001") == ["Exact", "Longer"]


def test_results_are_capped_after_ranking(store):
    # Sixty strangers from groups must not push out the one real chat.
    for i in range(60):
        store.contact(f"1555222{i:04d}@s.whatsapp.net", push="Dana")
    store.chat("15559990000@s.whatsapp.net", "Zed Dana", "2026-12-31 10:00:00+00:00")

    found = names("dana")

    assert len(found) == 5
    assert found[0] == "Zed Dana"
    assert len(whatsapp.search_contacts("dana", limit=100)) == 61


def test_a_whole_word_beats_letters_inside_another_name(store):
    store.chat("15551110001@s.whatsapp.net", "Joanna", "2026-12-31 10:00:00+00:00")
    store.chat("15551110002@s.whatsapp.net", "Annabel", "2026-12-30 10:00:00+00:00")
    store.chat("15551110003@s.whatsapp.net", "Ann Lee", "2026-01-01 10:00:00+00:00")
    store.contact("15551110004@s.whatsapp.net", push="Ann")

    # Someone you have chatted with still comes before a stranger's exact name.
    assert names("ann") == ["Ann Lee", "Annabel", "Joanna", "Ann"]


@pytest.mark.parametrize("query", ["+1 (555) 111-0001", "+15551110001", "555-111-0001", "0555 1110001", "15551110001"])
def test_phone_numbers_match_however_they_are_written(store, query):
    store.chat("15551110001@s.whatsapp.net", "Dana", "2026-12-31 10:00:00+00:00")

    assert names(query) == ["Dana"]


def test_a_phone_number_finds_a_chat_stored_under_the_lid(store):
    store.chat("900000000000001@lid", "Dana", "2026-12-31 10:00:00+00:00")
    store.lid("900000000000001", "15551110001")

    assert names("+1 555 111 0001") == ["Dana"]


def test_digits_inside_a_name_are_not_a_phone_search(store):
    store.contact("15552400001@s.whatsapp.net", full="Somebody")
    store.contact("15551110001@s.whatsapp.net", full="Studio 24")

    assert names("studio 24") == ["Studio 24"]


def test_a_misheard_name_falls_back_to_close_spellings(store):
    store.chat("15551110001@s.whatsapp.net", "Bryan Smith", "2026-12-31 10:00:00+00:00")
    store.chat("15551110002@s.whatsapp.net", "Zoe", "2026-12-31 11:00:00+00:00")

    [contact] = whatsapp.search_contacts("Brian")

    assert contact["name"] == "Bryan Smith"
    assert contact["approximate"] is True


def test_exact_matches_suppress_close_spellings(store):
    store.contact("15551110001@s.whatsapp.net", full="Brian")
    store.chat("15551110002@s.whatsapp.net", "Bryan", "2026-12-31 10:00:00+00:00")

    [contact] = whatsapp.search_contacts("Brian")

    assert contact["name"] == "Brian"
    assert "approximate" not in contact


def test_a_wrong_surname_does_not_return_everyone_with_the_first_name(store):
    store.chat("15551110001@s.whatsapp.net", "Chris Jones", "2026-12-31 10:00:00+00:00")

    assert names("Chris Vandermeer") == []


@pytest.mark.parametrize("query", ["900000000000002@lid", "Studio 24"])
def test_close_spellings_never_swap_an_identifier_or_number(store, query):
    store.contact("15551110001@s.whatsapp.net", full="Lida")
    store.contact("15551110002@s.whatsapp.net", full="Studio 54")

    assert names(query) == []


def test_close_spellings_ignore_strangers_from_groups(store):
    store.contact("15551110001@s.whatsapp.net", push="Bryan")

    assert names("Brian") == []


def test_a_full_jid_still_finds_its_contact(store):
    store.contact("15551110001@s.whatsapp.net", full="Dana")
    store.contact("900000000000001@lid", push="Dana")
    store.lid("900000000000001", "15551110001")

    assert names("15551110001@s.whatsapp.net") == ["Dana"]
    assert names("900000000000001@lid") == ["Dana"]


def test_a_chat_named_with_a_bare_number_is_not_a_name(store):
    store.chat("15551110001@s.whatsapp.net", "15551110001", "2026-12-31 10:00:00+00:00")
    store.contact("15551110001@s.whatsapp.net", push="Dana")

    assert names("dana") == ["Dana"]


def test_groups_and_broadcast_lists_are_not_contacts(store):
    store.chat("123456@g.us", "Dana's party", "2026-12-31 10:00:00+00:00")
    store.chat("status@broadcast", "Dana status", "2026-12-31 10:00:00+00:00")

    assert names("dana") == []


def test_names_match_case_insensitively_beyond_ascii(store):
    store.contact("15551110001@s.whatsapp.net", full="ÉLISE")

    assert names("élise") == ["ÉLISE"]


def test_blank_query_returns_nothing(store):
    store.contact("15551110001@s.whatsapp.net", full="Dana")

    assert names("   ") == []


def test_works_without_the_whatsmeow_store(store, monkeypatch, tmp_path):
    store.chat("15551110001@s.whatsapp.net", "Dana", "2026-12-31 10:00:00+00:00")
    monkeypatch.setattr(whatsapp, "WHATSMEOW_DB_PATH", str(tmp_path / "missing.db"))

    assert names("dana") == ["Dana"]
    assert not (tmp_path / "missing.db").exists()
