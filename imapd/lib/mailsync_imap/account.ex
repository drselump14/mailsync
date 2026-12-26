defmodule MailsyncImap.Account do
  @moduledoc "The connection settings of one account. Credentials are not part of it."

  @enforce_keys [:name, :host, :port, :tls]
  defstruct [:name, :host, :port, :tls, idle: [], elixir?: false]

  @type t :: %__MODULE__{
          name: String.t(),
          host: String.t(),
          port: :inet.port_number(),
          tls: boolean | :starttls,
          idle: [String.t()],
          # imap_backend is elixir in the config of mailsync
          elixir?: boolean
        }

  @doc "Reads an account from the JSON of `mailsync imapd accounts`."
  @spec from_json(map) :: t
  def from_json(
        %{"name" => name, "host" => host, "port" => port, "tls" => tls, "idle" => idle} = json
      ) do
    elixir? = json["backend"] == "elixir"
    %__MODULE__{name: name, host: host, port: port, tls: tls(tls), idle: idle, elixir?: elixir?}
  end

  defp tls("implicit"), do: true
  defp tls("starttls"), do: :starttls
  defp tls("none"), do: false
end
