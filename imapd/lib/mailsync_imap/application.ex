defmodule MailsyncImap.Application do
  @moduledoc """
  Starts a watcher for every idle folder of the accounts named in
  `MAILSYNC_IMAP_ACCOUNTS`. Without that variable nothing is watched.

  Environment:

    * `MAILSYNC_IMAP_ACCOUNTS` - account names, separated by commas, or `auto`: those
      with `imap_backend: elixir`
    * `MAILSYNC_BIN` - mailsync binary that has the `imapd` command
    * `MAILSYNC_IMAP_MODE` - `observe` (default) only writes the event log;
      `sync` also asks the running mailsync daemon to sync the folder
    * `MAILSYNC_IMAP_IDLE_MINUTES` - restart IDLE after this many minutes
    * `MAILSYNC_IMAP_API` - `on` also opens the socket for commands (see
      `MailsyncImap.Api`), with two connections per account; default `off`
    * `MAILSYNC_IMAP_WRITES` - `on` allows commands that change mail; default `off`
    * `MAILSYNC_IMAP_POLL_SECONDS` - also ask for the state of INBOX this often
      (see `MailsyncImap.Poller`); default: not at all
    * `MAILSYNC_IMAP_LOG` - event log file (default: standard output)
  """

  use Application

  alias MailsyncImap.{Api, Daemon, EventLog, Go, Poller, Session, Wake, Watcher}

  @impl true
  def start(_type, _args) do
    Supervisor.start_link(children(System.get_env()),
      strategy: :one_for_one,
      max_restarts: 10,
      max_seconds: 60,
      name: MailsyncImap.Supervisor
    )
  end

  @doc false
  @spec children(%{String.t() => String.t()}) :: [Supervisor.child_spec() | {module, term}]
  def children(env) do
    env |> Map.get("MAILSYNC_IMAP_ACCOUNTS", "") |> String.split(",", trim: true) |> children(env)
  end

  defp children([] = _names, _env), do: []

  defp children(names, env) do
    bin = Map.fetch!(env, "MAILSYNC_BIN")
    mode = env |> Map.get("MAILSYNC_IMAP_MODE", "observe") |> mode()
    {:ok, %{socket: socket, imapd_socket: path, accounts: accounts}} = Go.accounts(bin)
    known = Map.new(accounts, &{&1.name, &1})

    names =
      if names == ["auto"], do: for(%{elixir?: true} = a <- accounts, do: a.name), else: names

    watchers =
      for name <- names, account = Map.fetch!(known, name), folder <- account.idle do
        {Watcher,
         account: account,
         folder: folder,
         credential: &Go.credential(bin, name, &1),
         client_opts: client_opts(env),
         on_change: on_change(mode, socket, "#{name}/#{folder}")}
      end

    [{EventLog, env["MAILSYNC_IMAP_LOG"]}, Wake.registry(), Wake] ++
      watchers ++
      sessions(env, names, known, bin) ++
      pollers(env, names, mode, socket) ++
      api(env, names, path)
  end

  # A warm connection per account, for the pollers and the API.
  defp sessions(env, names, known, bin) do
    children =
      Enum.flat_map(names, fn name ->
        opts = [account: Map.fetch!(known, name), credential: &Go.credential(bin, name, &1)]

        [
          {Session, [name: session(name)] ++ opts},
          {Session, [name: session({:sync, name}), lazy: true] ++ opts}
        ]
      end)

    if api?(env) or is_map_key(env, "MAILSYNC_IMAP_POLL_SECONDS"),
      do: [{Registry, keys: :unique, name: MailsyncImap.Sessions} | children],
      else: []
  end

  defp session(name), do: {:via, Registry, {MailsyncImap.Sessions, name}}

  defp pollers(%{"MAILSYNC_IMAP_POLL_SECONDS" => seconds}, names, mode, socket) do
    interval = seconds |> String.to_integer() |> :timer.seconds()

    for name <- names do
      on_change = on_change(mode, socket, "#{name}/INBOX")
      {Poller, account: name, session: session(name), interval: interval, on_change: on_change}
    end
  end

  defp pollers(_env, _names, _mode, _socket), do: []

  defp api(env, names, path) do
    sessions = Map.new(names, &{&1, %{commands: session(&1), sync: session({:sync, &1})}})
    if api?(env), do: [{Api, path: path, sessions: sessions, writes: writes?(env)}], else: []
  end

  defp api?(env), do: env |> Map.get("MAILSYNC_IMAP_API", "off") |> on?()
  defp writes?(env), do: env |> Map.get("MAILSYNC_IMAP_WRITES", "off") |> on?()
  defp on?("on"), do: true
  defp on?("off"), do: false

  defp client_opts(%{"MAILSYNC_IMAP_IDLE_MINUTES" => minutes}),
    do: [idle_restart: minutes |> String.to_integer() |> :timer.minutes()]

  defp client_opts(_env), do: []

  defp mode("observe"), do: :observe
  defp mode("sync"), do: :sync

  defp on_change(:observe = _mode, _socket, _target), do: fn -> :ok end
  defp on_change(:sync = _mode, socket, target), do: fn -> Daemon.sync(socket, target) end
end
