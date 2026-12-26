defmodule MailsyncImap.Wake do
  @moduledoc """
  Notices that the computer slept, and tells the subscribers.

  Connections are usually dead after a sleep, and Erlang's timers do not run down
  during it (on macOS its clock is `CLOCK_UPTIME_RAW`). The wall clock does go on,
  so a sleep shows as wall time passing without monotonic time. A clock that is set
  forward looks the same; the extra reconnect does no harm.
  """

  use GenServer

  @registry MailsyncImap.WakeRegistry
  @tick 2_000
  @min_sleep 10_000

  @spec start_link(keyword) :: GenServer.on_start()
  def start_link(opts), do: GenServer.start_link(__MODULE__, opts)

  @doc "The registry of the subscribers. It must start before them."
  @spec registry() :: {module, keyword}
  def registry, do: {Registry, keys: :duplicate, name: @registry}

  @doc "The caller receives `{:woke, slept_ms}` after each sleep."
  @spec subscribe() :: :ok
  def subscribe do
    {:ok, _pid} = Registry.register(@registry, :woke, nil)
    :ok
  end

  @spec publish(non_neg_integer) :: :ok
  def publish(slept) do
    Registry.dispatch(@registry, :woke, fn entries ->
      for {pid, _value} <- entries, do: send(pid, {:woke, slept})
    end)
  end

  @doc "How long the computer slept between two clock readings, or 0."
  @spec slept({integer, integer}, {integer, integer}) :: non_neg_integer
  def slept({wall, mono} = _before, {wall_now, mono_now} = _now) do
    case wall_now - wall - (mono_now - mono) do
      gap when gap >= @min_sleep -> gap
      _gap -> 0
    end
  end

  @impl true
  def init(_opts) do
    schedule()
    {:ok, clocks()}
  end

  @impl true
  def handle_info(:tick, before) do
    schedule()
    now = clocks()

    case slept(before, now) do
      0 -> :ok
      slept -> publish(slept)
    end

    {:noreply, now}
  end

  defp schedule, do: Process.send_after(self(), :tick, @tick)
  defp clocks, do: {System.os_time(:millisecond), System.monotonic_time(:millisecond)}
end
