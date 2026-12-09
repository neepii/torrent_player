# What is a torrent player
`torrent_player` is a simple P2P video-on-demand software, is used to watch videos while download from torrent tracker on the fly
# How to use it
You should have mpv (media player) and ffmpeg

e.g. if you are on debian-like Linux distributions, use the following:
``` bash
sudo apt install mpv ffmpeg
```

The following are instructions to start using `torrent_player`:
``` bash
git clone https://github.com/neepii/torrent_player.git
cd torrent_player
go build ./src/main.go
./main <TORRENT_FILE>

# or you can use `go run`
go run ./src <TORRENT_FILE>
```
# Requirements from torrent file
A video file from torrent swarm should be in MP4 format with `+faststart` (an extension of MP4 that is essential for streaming)
