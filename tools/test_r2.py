import datetime as dt
import json
import os
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import r2_alert
import r2_stats


class R2Test(unittest.TestCase):
    def test_alert_transitions(self):
        data = dict(AllBytes=6_999_999_999, Peaks=[0]*30, ClassA=0, ClassB=0)
        with tempfile.TemporaryDirectory() as tmp, patch.object(r2_alert, "push") as push:
            state = Path(tmp) / "alerts.json"
            r2_alert.notify(data, state)
            push.assert_not_called()
            for step in (70, 85, 90, 95):
                data["AllBytes"] = step * 100_000_000
                r2_alert.notify(data, state)
                r2_alert.notify(data, state)
                push.assert_called_once()
                self.assertIn("9 GB" if step == 90 else str(step)+"%", push.call_args.args[0])
                push.reset_mock()
            data.update(AllBytes=0, ClassA=850000, ClassB=9500000, Peaks=[7_000_000_000]*30)
            push.side_effect = TimeoutError
            with self.assertRaises(TimeoutError):
                r2_alert.notify(data, state)
            self.assertTrue(json.loads(state.read_text())["pause"])
            push.side_effect = None
            r2_alert.notify(data, state)
            self.assertEqual(push.call_count, 2)
            for text in ("回落", "A 类", "B 类", "平均峰值"):
                self.assertIn(text, push.call_args.args[0])

    @patch.dict(os.environ, {"AZ_PROXY_R2_BUCKET": "private-one"})
    def test_bucket_coverage_and_trends(self):
        now = dt.datetime.now(dt.timezone.utc)
        start = now - dt.timedelta(days=30)
        daily = [dict(dimensions=dict(date=(start+dt.timedelta(days=i)).date().isoformat(),
                                     bucketName="private-one"), max=dict(payloadSize=10)) for i in range(30)]
        latest = [dict(dimensions=dict(bucketName=name, datetime=r2_stats.stamp(now)),
                       max=dict(payloadSize=n, objectCount=n)) for name, n in
                  [("private-one", 10), ("private-two", 20), ("private-one", 5)]]
        stats = dict(latest=latest, daily=daily, ops=[])
        names = {"private-one", "private-two"}
        result = r2_stats.summarize(stats, names, {}, now, start)
        self.assertNotIn("private-", json.dumps(result))
        self.assertEqual(result["AllBytes"], 30)
        self.assertEqual(result["Details"][0]["Peaks"], [None] * 30)
        self.assertEqual(result["Details"][1]["Peaks"], [10] * 30)
        with self.assertRaises(ValueError):
            r2_stats.summarize(stats, names | {"missing"}, {}, now, start)
