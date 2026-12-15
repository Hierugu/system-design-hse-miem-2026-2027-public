"""Первичная покупка билетов через API. Запуск на свободных местах в тестовом стенде."""
import argparse
import concurrent.futures
import json
from pathlib import Path
from urllib.request import Request, urlopen
from uuid import uuid4


def prepare(base, event, seat):
    owner = str(uuid4())

    def call(path, body=None, headers=None):
        req = Request(base + path, data=json.dumps(body).encode() if body is not None else None,
                      headers={"Content-Type": "application/json", **(headers or {})})
        with urlopen(req, timeout=15) as result:
            return json.load(result)

    admission = call(f"/v1/events/{event}/queue/join", {"user_id": owner})
    hold = call("/v1/holds", {"event_id": event, "seat_id": seat, "user_id": owner},
                {"X-Admission-Token": admission["token"]})
    order = call("/v1/orders", {"hold_ids": [hold["id"]], "user_id": owner},
                 {"Idempotency-Key": str(uuid4())})
    paid = call(f"/v1/orders/{order['id']}/pay", {}, {"Idempotency-Key": str(uuid4())})
    ticket, = call(f"/v1/users/{owner}/tickets")["tickets"]
    if paid["status"] != "paid" or ticket["seat_id"] != seat:
        raise RuntimeError(f"Первичная покупка места {seat} не завершена")
    return {"seat": seat, "ticket": ticket["id"], "owner": owner,
            "buyer": str(uuid4()), "listing": str(uuid4())}


if __name__ == "__main__":
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--base", default="http://localhost:8080")
    p.add_argument("--event", default="10000000-0000-4000-8000-000000000001")
    p.add_argument("--first-seat", type=int, default=1)
    p.add_argument("--count", type=int, default=1200)
    p.add_argument("--output", type=Path, required=True)
    args = p.parse_args()
    if args.output.exists() or args.count < 1:
        p.error("Нужны новый файл и положительное число билетов")
    with concurrent.futures.ThreadPoolExecutor(12) as workers:
        rows = list(workers.map(lambda seat: prepare(args.base, args.event, seat),
                                range(args.first_seat, args.first_seat + args.count)))
    args.output.parent.mkdir(parents=True, exist_ok=True)
    args.output.write_text(json.dumps(rows) + "\n")
    print(f"К перепродаже готовы {len(rows)} билетов.")
