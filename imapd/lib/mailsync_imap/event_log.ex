defmodule MailsyncImap.EventLog do
  @moduledoc """
  Writes one JSON object per line: what each watcher saw and when. It holds account
  and folder names, but nothing from the mails.
  """

  use GenServer

  @spec start_link(Path.t() | nil) :: GenServer.on_start()
  def start_link(path), do: GenServer.start_link(__MODULE__, path, name: __MODULE__)

  @spec write(map) :: :ok
  def write(event) do
    at = DateTime.utc_now() |> DateTime.truncate(:millisecond) |> DateTime.to_iso8601()
    GenServer.cast(__MODULE__, {:write, Map.put(event, :at, at)})
  end

  @impl true
  def init(nil = _path), do: {:ok, :stdio}

  def init(path) do
    with {:error, reason} <- File.open(path, [:append, :utf8]), do: {:stop, reason}
  end

  @impl true
  def handle_cast({:write, event}, device) do
    IO.puts(device, JSON.encode!(event))
    {:noreply, device}
  end
end
