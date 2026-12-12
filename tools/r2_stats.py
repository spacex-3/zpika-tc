"""Read Cloudflare analytics and emit a credential-free JSON snapshot."""
import collections
import datetime as dt
import json
import os
import sys
import urllib.request

QUERY = """query($id: string!, $start: Time!, $end: Time!, $last: Time!, $now: Time!) {
 viewer { accounts(filter: {accountTag: $id}) {
  daily: r2StorageAdaptiveGroups(limit: 10000, filter: {datetime_geq: $start, datetime_lt: $end}) {
    dimensions {date bucketName} max {payloadSize}
  }
  latest: r2StorageAdaptiveGroups(limit: 10000, filter: {datetime_geq: $last, datetime_lt: $now}, orderBy: [datetime_DESC]) {
    dimensions {datetime bucketName} max {payloadSize objectCount}
  }
  ops: r2OperationsAdaptiveGroups(limit: 1000, filter: {datetime_geq: $start, datetime_lt: $end}) {
    dimensions {actionType} sum {requests}
  }
 } }
}"""

A = set("""ListBuckets PutBucket ListObjects PutObject CopyObject CompleteMultipartUpload
CreateMultipartUpload LifecycleStorageTierTransition ListMultipartUploads UploadPart
UploadPartCopy ListParts PutBucketEncryption PutBucketCors PutBucketLifecycleConfiguration""".split())
B = set("""HeadBucket HeadObject GetObject UsageSummary GetBucketEncryption GetBucketLocation
GetBucketCors GetBucketLifecycleConfiguration""".split())
FREE = {"DeleteObject", "DeleteBucket", "AbortMultipartUpload"}


def stamp(value):
    return value.strftime("%Y-%m-%dT%H:%M:%SZ")


def snapshot():
    now = dt.datetime.now(dt.timezone.utc)
    end = now.replace(hour=0, minute=0, second=0, microsecond=0)
    start = end - dt.timedelta(days=30)
    variables = dict(id=os.environ["CLOUDFLARE_ACCOUNT_ID"], start=stamp(start),
                     end=stamp(end), last=stamp(now - dt.timedelta(days=1)), now=stamp(now))
    request = urllib.request.Request(
        "https://api.cloudflare.com/client/v4/graphql",
        data=json.dumps(dict(query=QUERY, variables=variables)).encode(),
        headers={"Content-Type": "application/json", "User-Agent": "tc-analytics/1",
                 "Authorization": "Bearer " + os.environ["CLOUDFLARE_API_TOKEN"]})
    with urllib.request.urlopen(request, timeout=20) as response:
        payload = json.load(response)
    if payload.get("errors"):
        raise ValueError("analytics unavailable")
    stats = payload["data"]["viewer"]["accounts"][0]
    if len(stats["daily"]) >= 10000 or len(stats["latest"]) >= 10000 or len(stats["ops"]) >= 1000:
        raise ValueError("truncated response")
    buckets = {}
    for group in stats["latest"]:
        buckets.setdefault(group["dimensions"]["bucketName"], group)
    shared = buckets[os.environ["AZ_PROXY_R2_BUCKET"]]
    peaks = collections.Counter()
    for group in stats["daily"]:
        peaks[group["dimensions"]["date"]] += group["max"]["payloadSize"]
    dates = [(start + dt.timedelta(days=i)).date().isoformat() for i in range(30)]
    if not all(day in peaks for day in dates):
        raise ValueError("missing samples")
    counts = collections.Counter()
    for group in stats["ops"]:
        action = group["dimensions"]["actionType"]
        if action not in FREE:
            counts["A" if action in A else "B" if action in B else "other"] += group["sum"]["requests"]
    return dict(Updated=stamp(now), Sample=shared["dimensions"]["datetime"],
                Buckets=len(buckets), Objects=shared["max"]["objectCount"],
                BucketBytes=shared["max"]["payloadSize"],
                AllBytes=sum(g["max"]["payloadSize"] for g in buckets.values()),
                Dates=dates, Peaks=[peaks[d] for d in dates], ClassA=counts["A"],
                ClassB=counts["B"], Other=counts["other"])


if __name__ == "__main__":
    try:
        print(json.dumps(snapshot(), separators=(",", ":")))
    except Exception as exc:
        sys.exit("R2 statistics unavailable: " + type(exc).__name__)
