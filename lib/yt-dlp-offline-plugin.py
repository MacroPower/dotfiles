"""yt-dlp plugin that replaces YouTube with a local test server.

lib/yt-dlp-check.nix loads the plugin into yt-dlp. The plugin gives the
YouTube extractor the player response of a video with English audio.
The video has a manual de-DE and a manual en-US subtitle track. The
extractor then names the subtitle tracks as it does for a video on
YouTube, and adds the translations of each manual track.

The server answers each request for an automatic subtitle track or a
translation with HTTP 429. TEST_VIDEO names the video file that the
server sends, and TEST_THUMBNAIL names the JPEG thumbnail of the video.
"""

import http.server
import os
import pathlib
import threading
import urllib.parse

from yt_dlp.extractor.youtube import YoutubeIE, _video

VIDEO = pathlib.Path(os.environ["TEST_VIDEO"]).read_bytes()
THUMBNAIL = pathlib.Path(os.environ["TEST_THUMBNAIL"]).read_bytes()
SUBTITLE = b"WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nhello\n"


class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        url = urllib.parse.urlsplit(self.path)
        query = urllib.parse.parse_qs(url.query)
        if url.path == "/video.mp4":
            status, body = 200, VIDEO
        elif url.path == "/thumbnail.jpg":
            status, body = 200, THUMBNAIL
        elif "kind" in query or "tlang" in query:
            status, body = 429, b""
        else:
            status, body = 200, SUBTITLE
        self.send_response(status)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
threading.Thread(target=server.serve_forever, daemon=True).start()
BASE = f"http://127.0.0.1:{server.server_port}"


def track(lang, **fields):
    kind = "&kind=asr" if fields else ""
    return {
        "baseUrl": f"{BASE}/timedtext?lang={lang}{kind}",
        "vssId": f".{lang}",
        "languageCode": lang,
        "name": {"simpleText": lang},
        "isTranslatable": True,
        **fields,
    }


PLAYER_RESPONSE = {
    "videoDetails": {"title": "test", "lengthSeconds": "1"},
    "streamingData": {
        _video.STREAMING_DATA_CLIENT_NAME: "web",
        _video.STREAMING_DATA_INNERTUBE_CONTEXT: {"client": {"clientName": "WEB"}},
        _video.STREAMING_DATA_FETCH_SUBS_PO_TOKEN: lambda required: None,
    },
    "captions": {
        "playerCaptionsTracklistRenderer": {
            "captionTracks": [
                track("de-DE"),
                track("en-US"),
                track("en", kind="asr", vssId="a.en"),
            ],
            "translationLanguages": [
                {"languageCode": lang, "languageName": {"simpleText": lang}}
                for lang in ("de", "en")
            ],
        }
    },
}
FORMAT = {
    "format_id": "18",
    "url": f"{BASE}/video.mp4",
    "ext": "mp4",
    "vcodec": "avc1",
    "acodec": "mp4a",
}



real_extract = YoutubeIE._real_extract


def extract_with_thumbnail(self, url):
    # The extractor adds thumbnails of i.ytimg.com, which need the internet.
    thumbnails = [{"url": f"{BASE}/thumbnail.jpg"}]
    return {**real_extract(self, url), "thumbnails": thumbnails}


YoutubeIE._real_extract = extract_with_thumbnail
YoutubeIE._initial_extract = lambda *args: (None, {}, {}, False, [PLAYER_RESPONSE], {})
YoutubeIE._list_formats = lambda *args: ({}, "not_live", [FORMAT], {})
