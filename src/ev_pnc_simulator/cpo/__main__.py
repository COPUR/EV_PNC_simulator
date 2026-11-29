"""CLI entry point for the OCPI 2.2.1 CPO simulator."""

from __future__ import annotations

import argparse

import uvicorn

from .app import create_app


def main() -> None:
    ap = argparse.ArgumentParser(description="Run the EV_PNC OCPI 2.2.1 CPO simulator.")
    ap.add_argument("--host", default="127.0.0.1")
    ap.add_argument("--port", type=int, default=8082)
    ap.add_argument("--public-url")
    args = ap.parse_args()
    app = create_app(base_url=args.public_url or f"http://{args.host}:{args.port}")
    uvicorn.run(app, host=args.host, port=args.port)


if __name__ == "__main__":
    main()
