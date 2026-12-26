defmodule MailsyncImap.Daemon do
  @moduledoc "Talks to the Go daemon over its control socket (one JSON line each way)."

  @timeout 5_000

  @doc ~S(Queues a sync of `target`, such as `"work/INBOX"`.)
  @spec sync(Path.t(), String.t()) :: :ok | {:error, term}
  def sync(socket, target) do
    opts = [:binary, active: false, packet: :line, buffer: 65_536]

    with {:ok, conn} <- :gen_tcp.connect({:local, socket}, 0, opts, @timeout) do
      reply = request(conn, %{cmd: "sync", target: target})
      :gen_tcp.close(conn)
      reply
    end
  end

  defp request(conn, request) do
    with :ok <- :gen_tcp.send(conn, [JSON.encode!(request), "\n"]),
         {:ok, line} <- :gen_tcp.recv(conn, 0, @timeout),
         {:ok, reply} <- JSON.decode(line) do
      result(reply)
    end
  end

  defp result(%{"ok" => true}), do: :ok
  defp result(%{"error" => text}), do: {:error, text}
end
