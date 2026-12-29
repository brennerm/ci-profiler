"""Prints the newest patch of GitLab Runner's last three minor versions, newest first. GitLab maintains only these."""
import json, re, urllib.request


def versions():
    newest = {}
    with urllib.request.urlopen("https://gitlab.com/api/v4/projects/gitlab-org%2Fgitlab-runner/releases?per_page=100", timeout=30) as r:
        for release in json.load(r):
            if m := re.fullmatch(r"v(\d+)\.(\d+)\.(\d+)", release["tag_name"]):
                major, minor, patch = map(int, m.groups())
                newest[major, minor] = max(patch, newest.get((major, minor), 0))
    last = sorted(newest, reverse=True)[:3]
    assert len(last) == 3, newest
    return [f"v{major}.{minor}.{newest[major, minor]}" for major, minor in last]


if __name__ == "__main__":
    print(*versions())
