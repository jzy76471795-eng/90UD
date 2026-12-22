"""Six original festival entries for the 90US native calendar snapshot."""

from struct import pack, unpack_from


# Source: CN private_festival_calendar.go. The six periods have zero start/end
# fields in the original, while the client's calendar indicator displays 1/1.
CALENDAR_ACTIVITIES = (
    (60001, 201601, "2016春节 · 问鼎天下"),
    (60002, 201605, "2016五一 · 梦幻贵族"),
    (60003, 201607, "2016夏日 · 盛晴狂欢"),
    (60004, 201701, "2017春节 · 猎龙者"),
    (60005, 201801, "2018春节 · 兽人守护神"),
    (60006, 201807, "2018夏日 · 热舞一夏"),
)
CALENDAR_TITLE_SUFFIX = " · 多买多送"
CALENDAR_DESCRIPTION = "查看本角色购买套数及各档赠礼，达成后自动通过邮件发放。"
CALENDAR_ROUTE = "package bonus window/0/0"


def _calendar_string(value: str) -> bytes:
    # The current US CN-compat dstring reader checks strict UTF-8 before CP949.
    data = value.encode("utf-8")
    return pack("<I", len(data)) + data


def _calendar_row(event_id: int, name: str) -> bytes:
    # Reader 0x19092E0. US omits CN's reserved u32 and two notice strings.
    return b"".join((
        pack("<HBBB", event_id, 1, 0, 4),
        _calendar_string(name + CALENDAR_TITLE_SUFFIX),
        _calendar_string(""),
        _calendar_string(CALENDAR_DESCRIPTION),
        pack("<II", 0, 0),
        _calendar_string(CALENDAR_ROUTE),
        _calendar_string(""),
        b"\x01",
    ))


def add_festival_calendar_to_feature_snapshot(body: bytes) -> bytes:
    """Append the originals to the current mileage/raid/attendance snapshot."""

    if len(body) < 3:
        raise ValueError("Truncated feature snapshot")
    count = unpack_from("<H", body)[0]
    if len(body) != 3 + 3 * count or body[-1] != 0:
        raise ValueError("Expected an unextended native feature snapshot")
    if count > 0xFFFF - len(CALENDAR_ACTIVITIES):
        raise ValueError("Too many calendar rows")

    reserved_ids = {id_ for id_, _, _ in CALENDAR_ACTIVITIES}
    for offset in range(2, len(body) - 1, 3):
        event_id, has_detail = unpack_from("<HB", body, offset)
        # Event 9 adds an extra tail before the active rows in this client.
        if has_detail or event_id == 9:
            raise ValueError("Unsupported feature snapshot extension")
        if event_id in reserved_ids:
            raise ValueError("Festival activity ID collision")

    # The 0x1CB client receives the native calendar row. Its event ID is the
    # festival key, leaving the original banner and extra arguments at zero.
    descriptors = b"".join(
        _calendar_row(event_id, name) for event_id, _, name in CALENDAR_ACTIVITIES
    )
    # Reader 0x1908142. US consumes 5 u32 values per active entry, CN uses 12.
    active = b"".join(pack("<H5I", id_, 0, 0, 0, 0, 0) for id_, _, _ in CALENDAR_ACTIVITIES)
    return (
        pack("<H", count + len(CALENDAR_ACTIVITIES))
        + body[2:-1]
        + descriptors
        + bytes((len(CALENDAR_ACTIVITIES),))
        + active
    )
