# Informe, parte 1: servicio, arquitectura y componentes

Esta parte describe la versión nativa, en Go: qué servicio ofrece y qué garantiza, qué procesos la forman y cómo se comunican, qué hace cada componente, cómo se resuelve cada una de las diecisiete decisiones de diseño y qué ponía Ray que ahora pone código propio. La [parte 2](2-operacion-y-fallos.md) del informe sigue una operación de principio a fin y explica los fallos dobles.

Cada decisión está razonada entera en [decisions.md](../decisions.md), con todas las alternativas y sus costes. Aquí se resume y se remite a su sección, citada entre comillas («…»). Las rutas de código son relativas a `native/`, y los valores son los de por defecto. El prototipo sobre Ray solo aparece donde hace algo distinto.

Notación: **S** = 5 almacenes, **N** = 3 réplicas por objeto, **F** = 2 caídas a la vez que se toleran. F cuenta componentes de cualquier tipo, pero solo la caída de un almacén, o de lo que lo sostiene, quita algo a los demás; por eso las garantías se escriben en almacenes caídos ([parte 2](2-operacion-y-fallos.md), sección 3.1).

---

## 1. Servicio y garantías

### Quién usa el sistema

- **Personas** que suben, buscan, escuchan y retiran música con licencia adecuada, con la orden `dtn`.
- **Guiones y experimentos**, que lanzan `dtn --json` y distinguen cada resultado por el código de salida.
- **El operador** de la máquina que aloja los nodos, que arranca el sistema, emite los certificados, provoca los fallos y reúne los registros con `deploy/cluster.sh`.

Cada cliente se identifica con un certificado que lleva un papel (ver «Quién puede hacer qué»): todos pueden buscar, listar y reproducir, y cada uno de los otros tres añade **una sola cosa**. `listener` no añade nada; `uploader` sube; `curator` retira; `admin` consulta las estadísticas de los almacenes. No se acumulan: un `curator` no puede subir, ni un `uploader` retirar.

### Operaciones y lo que observa el cliente

| Operación | Papel | Si sale bien | Errores |
|---|---|---|---|
| `dtn upload FILE --title T --artist A --license L` | `uploader` | El identificador de la pista, solo cuando está **confirmada**: todos sus objetos, el manifiesto el último, tienen 3 réplicas. | `Invalid`; `Conflict` si la pista o su grabación están retiradas; `Unavailable`, con resultado incierto; `Forbidden`. |
| `dtn search TEXTO`, `dtn list` | Cualquiera | Las pistas visibles y no retiradas, en orden por artista, título e identificador, y si el resultado es **completo** (dejaron de responder menos de N almacenes) con la lista de los que no respondieron. | `Invalid` (consulta de más de 200 caracteres). Nunca falla por falta de almacenes. |
| `dtn play TRACK_ID [--headless]` | Cualquiera | Una línea por evento (`started`, `segment_received`, `source_switch`, `stall_start`, `stall_end`, `finished`…) y un resumen con cortes, cambios de fuente y segmentos de cada almacén. `started` dice si se pudo comprobar la retirada (`withdrawal_checked`). Sin `--headless` además suena, si `dtn` se compiló con `-tags portaudio` (3.6). | `Invalid`; `NotFound` si no existe o está retirada; `Unavailable`, también sin `--headless` en un `dtn` compilado sin sonido. |
| `dtn withdraw TRACK_ID --reason R [--only-track]` | `curator` | Nada. Si lo pedido ya estaba retirado, no escribe nada y responde éxito. | `Invalid`, `NotFound`, `Unavailable` con resultado incierto, `Forbidden`. |

**Códigos de salida** (ver «Cómo se usa el sistema desde fuera»): 0 éxito, también con un resultado incompleto, que se indica en la salida; 2 `Invalid`; 3 `NotFound`; 4 `Unavailable`; 5 `Conflict`; 6 `Forbidden`; 1 cualquier otro final, incluido un error de configuración. En `play`, el código dice cómo terminó la sesión: 0 con `finished`, el de su error con `failed` y 130 si se detuvo con Ctrl-C. Lo aplican `exitCodes`, `report` y `play` en `cmd/dtn/main.go`.

**Identificador de operación.** Todo error lleva el `op_id` de su operación, salvo los que se producen antes de que empiece: un error de configuración, que no haya almacenes en marcha o un papel que no permite la operación. Esos lo dan nulo (`report` solo lo escribe si el error lo trae), y por eso un `Unavailable` sin `op_id` nunca deja un resultado incierto: no se intentó nada.

### Modelo de fallos

Se toleran (ver «Qué debe hacer el sistema», «Modelo de fallos»): caídas de proceso con recuperación, caídas de nodo (con su disco, sin él o para siempre), lentitud, pérdida de mensajes, particiones y corrupción en disco. Un almacén que no responde cuenta como caído. No se toleran fallos bizantinos ni un fallo de la máquina física, que comparten todos los nodos. Cada fallo se provoca con una orden de `cluster.sh`, que lo anota con su hora en `logs/faults.jsonl`.

### Qué garantiza

Cada garantía es de uno de estos tipos: **corrección**, se cumple siempre que se cumplan los supuestos; **objetivo**, se persigue y se mide, pero puede no alcanzarse; **límite**, lo que el sistema no hace, dicho de antemano; y **semántica**, qué significa una respuesta. Estas son las principales. La lista completa, con la función que hace cumplir cada una, está en el [anexo de garantías](anexo-garantias.md), de donde salen los números.

**Con como mucho 2 almacenes caídos:**

| Garantía | Tipo | Cómo se consigue |
|---|---|---|
| **Lo confirmado no se pierde.** Toda pista cuya subida se confirmó se sigue pudiendo leer. (G1, G32, G48) | Corrección | 3 copias en almacenes distintos, cada una forzada a disco antes de confirmar. Con dos caídos queda una. |
| **Se puede seguir subiendo y retirando.** (G1) | Corrección | Quedan 3 almacenes, los que pide una escritura. Si uno del orden no responde, se usa el siguiente. |
| **La música no se corta.** (G7) | Objetivo | Hay 16 s de audio pedidos por delante, y a los 20 ms sin respuesta se pide el segmento a otra réplica. |
| **Una búsqueda encuentra todas las pistas confirmadas** y ninguna retirada. (G23, G38) | Corrección | Se pregunta a los 5 almacenes. Cada pista y cada retirada está al menos en 3, así que alguno de los que responden la tiene. |
| **Nunca se dice «no existe» de algo que existe.** (G13) | Corrección | `NotFound` exige que lo nieguen tantos almacenes que ninguna copia pueda estar en los que callan. Si no, es `Unavailable`. |
| **Una pista retirada no vuelve.** No se puede reproducir ni subir otra vez. (G43, G45) | Corrección | La retirada es un objeto más, que nadie borra, y se consulta antes de subir y de reproducir. |
| **Las 3 copias vuelven solas.** (G52, G53) | Objetivo | Cada almacén vivo repara, sin esperar a ningún coordinador. |

**Siempre, aunque caigan más:**

| Garantía | Tipo | Cómo se consigue |
|---|---|---|
| **Nunca suena un audio distinto del guardado,** ni se salta un trozo: suena bien o termina con un error. (G6, G50) | Corrección | El nombre de cada objeto es el hash de sus bytes. Lo comprueban el almacén al enviar y el cliente al recibir. |
| **Una pista a la vista está entera.** (G31) | Corrección | El manifiesto, que es lo que la hace visible, se escribe cuando todo lo demás ya tiene sus copias. |
| **Repetir una subida es seguro.** Un error al subir significa que no se sabe si se completó. (G34) | Semántica | El mismo contenido da los mismos identificadores: no hay duplicados, solo se completa lo que falta. |
| **En una partición, solo un lado puede escribir.** (G64) | Corrección | Una escritura pide 3 de 5 almacenes, que es mayoría. |
| **Nadie hace lo que su papel no permite.** (G68) | Corrección | Cada almacén comprueba el certificado en cada petición, antes de que tenga efecto. |
| **La limpieza no borra nada en uso.** (G58, G59) | Corrección | Cada almacén borra solo sus copias, solo si respondieron todos y solo pasado un día. |

**Lo que no garantiza:**

- **Con 3 o más almacenes caídos** no se puede subir ni retirar, y algunas pistas no suenan. El sistema lo dice: `Unavailable`, o una búsqueda marcada como incompleta (G2, G28).
- **En el lado pequeño de una partición** puede sonar una pista que se retiró en el otro, y la reproducción avisa de que no pudo comprobarlo (G46).
- **Si falla la máquina que aloja los nodos,** falla todo: los nodos son independientes entre sí, no de ella (G3).
- **Un almacén con certificado se considera honesto,** y un certificado robado vale hasta que se vuelven a emitir todos (G70, G72).

---

## 2. Arquitectura sin Ray

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../architecture-native-dark.png">
  <img alt="Diagrama de la versión nativa: en una máquina anfitriona, a la izquierda los clientes (orden dtn, panel web con su navegador y administración, más ffmpeg y la tarjeta de sonido) y las herramientas del operador (cluster.sh, dtn-certs, Docker y dtn-faults); a la derecha, dentro de la red dtn-net, cinco nodos, cada uno con su supervisor dtn-node, su almacén dtn-store y su disco. Los clientes abren una conexión con cada almacén, los almacenes forman una malla entre sí por la que se sondean y se reparan, y dos líneas discontinuas marcan los límites de confianza." src="../architecture-native-light.png">
</picture>

El diagrama, cómo leerlo y cómo se observó cada proceso y cada conexión con el sistema en marcha están en [architecture-native.md](../architecture-native.md). Aquí se resume.

### Nodos y procesos

Un **nodo** es un contenedor con su red, su IP fija en `dtn-net` (`10.77.0.11` a `10.77.0.15`) y su volumen de datos. Hay cinco, y no hay ningún proceso central: ni registro, ni coordinador, ni agente de reparación único.

| Proceso | Dónde | Cuántos | Código | Qué hace |
|---|---|---|---|---|
| Supervisor (`dtn-node`) | Cada nodo, PID 1 | 5 | `cmd/dtn-node` | Arranca el almacén, espera a que termine y lo relanza con espera creciente. |
| Almacén (`dtn-store`) | Cada nodo, hijo del supervisor, `:7400` | 5 | `cmd/dtn-store`, `internal/store`, `internal/rpc`, `internal/repair` | Guarda objetos en su disco, comprueba hashes y papeles, repara y limpia sus copias. |
| Orden `dtn` | Máquina anfitriona | Uno por orden | `cmd/dtn`, `internal/client`, `internal/cluster`, `internal/detector`, `internal/playback` | Sube, busca, reproduce y retira; decide a qué almacenes pedir cada cosa. `dtn panel` además sirve una página en `127.0.0.1` (3.9). |
| `ffmpeg` / `ffprobe` | Máquina anfitriona, hijos de `dtn` | Los que lanza cada subida o reproducción | `internal/media`, `internal/playback` | Comprueba y recodifica al subir; decodifica al reproducir. |
| Administración (`dtn-admin`) | Contenedor de usar y tirar en `dtn-net` | Uno por orden | `cmd/dtn-admin` | `status`, `stats` y `trace`. |
| `cluster.sh`, `dtn-certs`, Docker, `dtn-faults` | Máquina anfitriona | Los que lanza el operador | `deploy/cluster.sh`, `cmd/dtn-certs`, `deploy/Dockerfile` | Herramientas del operador: crear nodos y certificados, provocar fallos, reunir registros. |

### Caminos de comunicación

Todas las conexiones de red entre procesos del sistema son gRPC sobre TLS mutuo (`internal/rpc`, `internal/identity`). Las demás filas son entre un proceso y sus hijos, o acciones del operador.

| De | A | Qué viaja |
|---|---|---|
| `dtn` | Los 5 almacenes | Una conexión por almacén, desde el principio de la orden: saludo (`ping`), `put`, `get`, `search` y `tombstones`. |
| `dtn-admin` | Los 5 almacenes | `ping` y `stats`. |
| Almacén | Los otros 4 | Una conexión persistente con cada uno: `ping` de los sondeos, `survey` en cada ronda de reparación y `put` al reponer una réplica. Al arrancar, una conexión breve para comprobar nombre, S y N. |
| Supervisor | Almacén | Proceso padre e hijo: arranque, espera y relanzamiento. |
| `dtn` | `ffmpeg` | Al subir, archivos en una carpeta temporal; al reproducir, tuberías. |
| `dtn` | Tarjeta de sonido | Las muestras ya decodificadas, con PortAudio, dentro del mismo proceso (3.6). |
| `dtn panel` | Los 5 almacenes | Lo mismo que `dtn`, con una conexión por almacén y por certificado, y `ping` cada 2 s con la vista «Sistema» abierta. |
| Navegador de la misma máquina | `dtn panel` | HTTP en `127.0.0.1`: la página, las órdenes, el estado de los almacenes y los eventos de la reproducción (G75). |
| `dtn panel`, si se arranca con `--faults` | `cluster.sh` | Proceso padre e hijo: una orden de fallo cada vez. |
| `cluster.sh`, `dtn-faults` | Contenedores y su red | Fuera del sistema: `docker kill`/`start`, señales al almacén, `tc netem` y `nft`. |

Todos los procesos leen el mismo archivo de miembros, `deploy/members.json`, con la dirección de cada almacén.

### Límites de confianza

Hay tres zonas (detalle en architecture-native.md, «Límites de confianza»): la **máquina anfitriona**, donde el operador lo controla todo; la **zona de los almacenes**, procesos con certificado `store` que pueden caer pero no mentir; y los **clientes**, que solo pueden lo que su papel permite. Toda conexión que entra en la zona de los almacenes lleva TLS mutuo, y el almacén comprueba el papel en cada petición (G68, G69).

### Qué cae junto

- **El almacén:** solo su proceso. El supervisor lo relanza en 0,1 s con una encarnación nueva, y su índice se reconstruye desde el disco.
- **El supervisor o el nodo:** el nodo entero. Nadie lo relanza dentro del sistema; pasados `DTN_STORE_LOST_SECONDS`, los demás reponen sus réplicas.
- **Un cliente:** solo lo que hacía. Una subida a medias no deja nada visible.
- **La máquina anfitriona:** todo. Es el fallo correlacionado que el modelo de fallos no tolera.

---

## 3. Componentes

Cada perfil sigue el mismo orden: responsabilidad, dónde corre, entradas y salidas, estado propio, dependencias y protocolo; después, cómo decide, por qué es así y qué pasa cuando falla él o algo de lo que depende.

### 3.1 Almacén (`dtn-store`)

| | |
|---|---|
| **Responsabilidad** | Guardar objetos inmutables de forma durable, entregarlos comprobados, responder búsquedas sobre sus manifiestos y lápidas, y limitar su propia carga. |
| **Dónde corre** | Un proceso por nodo, hijo del supervisor, en `:7400`. |
| **Entradas y salidas** | Entran `put`, `get`, `search`, `tombstones`, `survey`, `inventory`, `ping` y `stats` (contract.md, § 7). Sale el objeto, el resultado o un error con su clase. |
| **Estado propio** | En disco: `objects/` (un archivo por objeto, con su SHA-256 por nombre), `quarantine/`, `tmp/`, `LOCK`, `incarnation` y `cluster.json` (S y N). En memoria: el índice de objetos con su tamaño y antigüedad, los manifiestos, las lápidas por `track_id` y por `original`, y los contadores de `stats`. |
| **Depende de** | Su disco, su certificado y el archivo de miembros. |
| **Protocolo** | Servidor gRPC con TLS mutuo (`rpc.NewServer`). Cada petición lleva `op_id`, intento, prioridad y el nombre, S, N y versión que espera quien la envía. |

**Cómo decide.** `server.accept` rechaza sin efecto lo que no viene con certificado, con un papel que no lo permite, sin plazo o para otro almacén, S o N. `Store.admit` admite una petición si hay sitio, en total y de fondo, y si no la rechaza en el acto por saturación. `Store.PutFrom` escribe a un temporal mientras llega, comprueba el hash y la clase del objeto, pregunta a `MayPut` y solo entonces le da su nombre. `Store.GetTo` comprueba el hash entero antes de enviar.

**Por qué así.** Un archivo por objeto con escritura atómica hace que «confirmado» signifique «sobrevive a un reinicio» sin base de datos («Cómo guarda un almacén sus objetos»). Rechazar en el acto deja al cliente pedir a otra réplica en vez de esperar en una cola («Qué hace un almacén cuando está al máximo de peticiones»).

**Si falla él.** Si cae, el supervisor lo relanza; `Store.Open` toma el bloqueo de la carpeta, incrementa la encarnación y reconstruye el índice, y solo después escucha. Lo escrito mientras estuvo caído lo repone la reparación. Si se cuelga, el supervisor no lo ve: los clientes lo evitan por sus plazos y los demás almacenes lo dan por perdido pasado `DTN_STORE_LOST_SECONDS`.

**Si falla aquello de lo que depende.** Una copia dañada en disco se aparta a cuarentena al leerla o en la comprobación periódica, y desaparece de su inventario, así que la reparación la repone. Si la carpeta ya está bloqueada por otro proceso, o se creó con otro S o N, no arranca, y el supervisor lo vuelve a intentar con espera creciente. Con un error de configuración (un valor mal escrito, un certificado que falta o no es suyo, o un S o un N distintos de los de otro almacén) termina con código 2, y el supervisor deja de intentarlo.

### 3.2 Reparación (`internal/repair`, dentro de cada almacén)

| | |
|---|---|
| **Responsabilidad** | Devolver cada objeto a N réplicas, llevar cada lápida a todos los almacenes, borrar las copias propias que nadie usa y recortar las copias de más. |
| **Dónde corre** | Dentro de cada uno de los cinco procesos `dtn-store`, como trabajo de fondo. |
| **Entradas y salidas** | Entran las respuestas a `ping` (sondeos cada `DTN_PROBE_INTERVAL_SECONDS`) y a `survey` (inventario, manifiestos y lápidas de cada almacén). Salen `put` hacia otros almacenes y borrados de sus propias copias. |
| **Estado propio** | En memoria, por cada otro almacén: el identificador de su último arranque, desde cuándo calla, si está perdido y su último inventario. Nada en disco. |
| **Depende de** | Su almacén local y las conexiones con los otros cuatro. |
| **Protocolo** | Cliente gRPC con certificado `store`, con prioridad de fondo. |

**Cómo decide.** `Repairer.probed` anota cuándo calla, vuelve o se reinicia cada almacén, y lo da por perdido tras `DTN_STORE_LOST_SECONDS`; cada uno de esos cambios pide una ronda, además de la periódica. En cada ronda, `repair.plan` mira solo los objetos que guarda: repara aquellos en los que es el primer almacén del orden de colocación entre los que tienen copia, releva a los anteriores si tras dos periodos el objeto sigue incompleto, cuenta como réplicas las de un almacén que calla sin estar perdido, y borra o recorta solo sus propias copias y solo si respondieron todos. Repone primero lo que tiene menos réplicas.

**Por qué así.** No necesita elegir responsable: copiar un objeto inmutable dos veces no hace daño, así que basta con que cada almacén decida con su vista («Cómo se recupera la redundancia perdida»). El plazo de pérdida evita copiar todo lo que guarda un almacén que solo se reinició.

**Si falla él.** Cae con su almacén, y los demás siguen reparando. Al volver, empieza sin saber cuánto lleva callado cada uno (G57).

**Si falla aquello de lo que depende.** Un almacén colgado solo se deja fuera a sí mismo, porque `survey` es una sola petición con plazo. Uno saturado se reintenta con espera (`patiently`). Una copia que falla se reintenta en la ronda siguiente.

### 3.3 Supervisor (`dtn-node`)

| | |
|---|---|
| **Responsabilidad** | Mantener en marcha el almacén de su nodo. |
| **Dónde corre** | PID 1 de cada contenedor. |
| **Entradas y salidas** | Entra la terminación del almacén y las señales del contenedor; sale el arranque del almacén y una línea de registro por arranque y por caída con su causa. |
| **Estado propio** | Solo la espera actual entre relanzamientos. |
| **Depende de** | El ejecutable `dtn-store` de la imagen. |
| **Protocolo** | Proceso padre e hijo. |

**Cómo decide.** `supervise` espera de `DTN_RESTART_FIRST_MS` a `DTN_RESTART_MAX_MS`, duplicando, y vuelve al mínimo si el almacén aguantó `DTN_RESTART_MAX_MS`. Si el almacén termina con código 2 (configuración), no lo relanza y termina también.

**Por qué así.** La decisión de relanzar queda dentro del sistema y se registra, en vez de en la política de Docker («Qué pasa cuando un almacén cae y vuelve»).

**Si falla él.** Muere el contenedor, y con él el almacén (`Pdeathsig`): es la caída de nodo, ya cubierta.

**Si falla aquello de lo que depende.** Un almacén que cae en bucle se relanza cada vez más despacio; uno colgado no se relanza.

### 3.4 Orden `dtn` y biblioteca del cliente (`cmd/dtn`, `internal/client`)

| | |
|---|---|
| **Responsabilidad** | Las cuatro operaciones del contrato, con su orden de escritura, su comprobación de lápidas y su forma de responder. |
| **Dónde corre** | Un proceso por orden, fuera de los nodos. |
| **Entradas y salidas** | Entran los argumentos, la configuración `DTN_*`, el certificado y el archivo de miembros. Sale el resultado (texto o `--json`), el código de salida, el registro (`DTN_LOG_FILE`) y la historia (`DTN_HISTORY_FILE`). |
| **Estado propio** | El `op_id` de cada operación; una copia privada del archivo al subir. Nada compartido con otros clientes. |
| **Depende de** | La capa de replicación (3.5), `ffmpeg` y `ffprobe`, y el motor de reproducción (3.6). |
| **Protocolo** | Llama a la capa de replicación; hacia fuera, la línea de órdenes (decisions.md, «Cómo se usa el sistema desde fuera»). |

**Cómo decide.** `Client.upload` valida, copia, recodifica, construye el manifiesto (y con él el identificador), consulta las lápidas, escribe todo menos el manifiesto y por último el manifiesto. `Client.search` une las respuestas, aplica las retiradas y ordena. `Client.withdraw` no escribe otra lápida si una existente ya cubre lo pedido (`Tombstone.Covers`). `client.operation` da a cada operación su plazo, su `op_id` y sus dos líneas de historia.

**Por qué así.** El manifiesto al final y los identificadores por hash dan una subida que se puede repetir sin coordinación («Cuándo se considera completa una subida»).

**Si falla él.** Cae solo esa orden. Una subida a medias deja objetos sin manifiesto, que nadie ve y que la limpieza borra pasado el periodo de gracia.

**Si falla aquello de lo que depende.** Sin ningún almacén, `Unavailable` sin `op_id` (salvo `search` y `list`, que responden vacío e incompleto). Si `ffmpeg` no puede leer el archivo, `Invalid`. Si no puede escribir el registro, avisa y sigue.

### 3.5 Replicación en el cliente (`internal/cluster`, `internal/detector`)

| | |
|---|---|
| **Responsabilidad** | Decidir a qué almacenes pedir cada cosa: escribir en 3, leer de 1 con cambio de fuente, preguntar a los 5 al buscar. Sospechar de los almacenes que fallan y readmitirlos. |
| **Dónde corre** | Dentro de cada proceso `dtn`. |
| **Entradas y salidas** | Entran objetos, identificadores y consultas; salen objetos con la traza de qué almacén los entregó (`ReadTrace`) o un error de clase `NotFound` o `Unavailable`. |
| **Estado propio** | En memoria, por almacén: la conexión, SRTT y RTTVAR, si es sospechoso, las peticiones en curso y el objeto con que se le sondeará. El presupuesto de reintentos de los últimos 10 s. |
| **Depende de** | Las conexiones gRPC con los cinco almacenes y el archivo de miembros. |
| **Protocolo** | Cliente gRPC (`rpc.Conn`): una petición por llamada, siempre con plazo. |

**Cómo decide.** Para leer (`GetTraced`), las candidatas son los 3 primeros almacenes no sospechosos del orden; pide a la que tiene menos peticiones en curso, duplica a la siguiente si no responde tras el retraso de duplicación, y si falla sigue bajando. La petición que pierde se deja hasta su plazo de sospecha (`linger`), para que un almacén colgado llegue a sospechoso. Para escribir (`Put`), envía a los 3 primeros no sospechosos y sustituye al que falla o vence su plazo, que crece con el tamaño a `DTN_MIN_WRITE_MBPS`; a uno saturado lo reintenta. Las lápidas van a todos (`PutEverywhere`). El detector (`Detector.Observe`, `Timeout`, `HedgeDelay`) sigue a Jacobson y Karels.

**Por qué así.** Las peticiones duplicadas diferidas dan casi todo el beneficio de pedir a dos réplicas con muy poca carga extra, y la réplica menos ocupada reparte una pista muy escuchada («De qué réplica se lee»). Sospechar es local y reversible; no mueve datos («Cómo se detecta que un almacén falla»).

**Si falla él.** Cae con su proceso `dtn`. No deja estado en ningún sitio.

**Si falla aquello de lo que depende.** Un almacén que rechaza la conexión, la corta o vence su plazo pasa a sospechoso y se sondea cada `DTN_TIMEOUT_MAX_MS`, con una lectura del objeto que no entregó o, si no había ninguno, con `ping`; vuelve cuando responde. Si se agota el presupuesto, deja de duplicar pero nunca de probar las demás réplicas.

### 3.6 Reproducción (`internal/playback`, con `ffmpeg`)

| | |
|---|---|
| **Responsabilidad** | Reproducir una pista con su propio reloj, medir cada corte y nunca entregar un segmento incorrecto ni saltarse uno. |
| **Dónde corre** | Dentro del proceso `dtn play`, con un `ffmpeg` hijo como decodificador. |
| **Entradas y salidas** | Entran el manifiesto y los segmentos que lee la capa de replicación; salen los eventos y el resumen. |
| **Estado propio** | La ventana de segmentos pedidos y recibidos, el PCM decodificado, la posición y los contadores de cortes y cambios de fuente. |
| **Depende de** | La capa de replicación, `ffmpeg` y una salida (`playback.Output`). Con `--headless`, `playback.Headless`: el reloj de una tarjeta de sonido, que cada 20 ms pide 20 ms de muestras y las descarta. Sin él, `playback.Speakers` (`speakers.go`), la tarjeta por defecto a través de PortAudio: una goroutine pide 20 ms a la sesión y los escribe, y espera mientras la cola de la tarjeta, de 200 ms, está llena; el ritmo es el de la tarjeta, y un corte suena hasta 200 ms después de medirse. Solo existe en un `dtn` compilado con `-tags portaudio`, que necesita cgo; en otro, `dtn play` sin `--headless` termina con `Unavailable` (`execute`, `cmd/dtn`; `speakers_none.go`). |
| **Protocolo** | Tuberías con `ffmpeg`; eventos hacia quien escucha la sesión. |

**Cómo decide.** `Session.fetch` pide todo segmento que empieza dentro de `DTN_BUFFER_SECONDS`. `Session.feed` entrega al decodificador solo el siguiente en orden. Empieza a sonar con `DTN_PREROLL_SECONDS` decodificados; un corte empieza cuando la salida pide y no hay, y termina con `DTN_RESUME_SECONDS`. `Session.read` reintenta un segmento con espera exponencial y variación aleatoria hasta `DTN_GIVE_UP_SECONDS`, y termina enseguida si ningún almacén lo tiene.

**Por qué así.** Decodificar y entregar las muestras con un reloj propio hace que un corte medido sea un corte que se oye («Cómo se reproduce una pista»). Medir la ventana en segundos protege siempre el mismo tiempo («Cuánto audio se pide por adelantado»).

**Si falla él.** Cae con `dtn`. No deja nada.

**Si falla aquello de lo que depende.** Si `ffmpeg` termina antes de tiempo o la salida no se abre, la sesión termina con `failed`. Una réplica que falla se sustituye sin que se note mientras quede audio en el búfer (G7).

### 3.7 Identidad y certificados (`internal/identity`, `dtn-certs`)

| | |
|---|---|
| **Responsabilidad** | Que cada proceso sepa con quién habla y qué papel tiene. |
| **Dónde corre** | `dtn-certs` en un contenedor sin red, al crear el sistema; la comprobación, en cada conexión de cada proceso. |
| **Entradas y salidas** | `dtn-certs` recibe papel y nombre y da certificado y clave. Cada conexión recibe el certificado del otro extremo y da su identidad (`dtn://PAPEL/NOMBRE`). |
| **Estado propio** | La autoridad y su clave, en `deploy/certs` de la máquina anfitriona; un certificado y una clave por nodo y por cliente. |
| **Depende de** | Nada en marcha: los certificados se emiten una vez. |
| **Protocolo** | TLS 1.3 mutuo, sin reanudación de sesiones. |

**Cómo decide.** El servidor exige y verifica el certificado del cliente (`Credentials.Server`). El cliente acepta solo el certificado `store/NOMBRE` que el archivo de miembros espera en esa dirección (`Credentials.Client`). El papel se convierte en permisos en `internal/rpc/access.go`.

**Por qué así.** TLS mutuo autentica los dos extremos con la misma garantía, también entre almacenes, y lleva el papel en el propio certificado («Quién puede hacer qué»).

**Si falla él.** No hay proceso que pueda caer. Un certificado caducado o ajeno impide arrancar o conectarse, como error de configuración.

**Si falla aquello de lo que depende.** Un almacén sin certificado válido cuenta como uno que no responde y no detiene a los clientes; si ninguno es de confianza, la orden termina con error de configuración.

### 3.8 Administración y herramientas del operador (`dtn-admin`, `cluster.sh`, `dtn-faults`)

| | |
|---|---|
| **Responsabilidad** | Arrancar y detener el sistema, provocar los fallos del modelo de fallos y reunir la evidencia: estado, estadísticas y registros de una operación. |
| **Dónde corre** | `cluster.sh` en la máquina anfitriona; `dtn-admin` y `dtn-faults` en contenedores de usar y tirar. |
| **Entradas y salidas** | Órdenes del operador (`up`, `kill`, `start`, `crash`, `freeze`, `resume`, `lose-disk`, `corrupt`, `netem`, `mute`, `partition`, `heal`, `status`, `stats`, `trace`). Salen el estado, las estadísticas, los registros de un `op_id` y `logs/faults.jsonl`. |
| **Estado propio** | `logs/faults.jsonl` y la clave de la autoridad. |
| **Depende de** | Docker y los almacenes. |
| **Protocolo** | Docker para los nodos; gRPC con certificado `admin` para `status` y `stats`. |

**Cómo decide.** No decide nada del sistema: cada orden hace una sola cosa y la anota. `cluster.sh trace OP_ID` une los registros de los nodos y del cliente y los ordena con `dtn-admin trace`.

**Por qué así.** Provocar fallos no es una operación del sistema: quien controla la máquina ya lo controla todo («Quién puede hacer qué»). Un contenedor auxiliar que entra en la red del nodo evita dar privilegios de red a los nodos.

**Si falla él.** Ninguna operación del sistema depende de él.

**Si falla aquello de lo que depende.** `stats` y `status` muestran qué almacenes no respondieron.

### 3.9 Panel web (`dtn panel`, `internal/panel`)

| | |
|---|---|
| **Responsabilidad** | Usar el sistema desde un navegador de la misma máquina: buscar, reproducir, subir y retirar, y ver qué almacén entrega cada segmento. Si se le pide al arrancar, también provocar fallos. No añade ninguna garantía: todo se puede hacer también con `dtn` y `cluster.sh`. |
| **Dónde corre** | En la máquina anfitriona, dentro del proceso `dtn panel`. Escucha en `127.0.0.1`, puerto 8410 por defecto. |
| **Entradas y salidas** | Entran las órdenes de la página y, al subir, el archivo de audio. Salen la página, las pistas encontradas, el estado de los almacenes y los eventos de la reproducción. |
| **Estado propio** | La reproducción en curso, una como mucho. |
| **Depende de** | La biblioteca del cliente (3.4), el motor de reproducción (3.6) y los certificados que recibe al arrancar: el de quien escucha y, si se añaden, los de `uploader` y `curator`. Para provocar fallos, `cluster.sh` (3.8). |
| **Protocolo** | HTTP en `127.0.0.1` hacia el navegador; hacia los almacenes, el mismo gRPC que `dtn`. |

**Cómo decide.** Para cada operación usa el certificado que la permite, y la página solo muestra las que están permitidas. Una orden de reproducir sustituye a la anterior, aunque esta todavía se esté abriendo. Pregunta a cada almacén cada 2 s si responde. Cada botón de fallo ejecuta una orden de `cluster.sh`, de una en una.

**Por qué así.** Usa el mismo motor que `dtn play`, así que lo que se ve es lo que se mide. Separar los certificados mantiene la regla de que ningún papel puede subir y retirar («El panel de la versión nativa»).

**Si falla él.** Se detiene la reproducción que llevaba. Los almacenes y los demás clientes no lo notan.

**Si falla aquello de lo que depende.** Un almacén caído aparece como «no responde», y la reproducción sigue con otra réplica. Si una operación falla, la página muestra la clase de error y el `op_id`.

---

## 4. Las diecisiete decisiones

Cada decisión dice qué se eligió y qué se descartó, y remite a sus secciones de decisions.md y a las garantías del [anexo](anexo-garantias.md) que permiten comprobarla.

**1. Comunicación: qué protocolo une a los procesos.** gRPC con Protocol Buffers sobre TLS mutuo, con una conexión explícita por almacén y sin reintentos, reparto de carga, resolución de nombres ni proxies de gRPC: a qué almacén va cada petición y si se repite lo decide nuestro código. Toda petición lleva plazo; la cancelación llega al almacén; cada error viaja con su clase y sus campos; los objetos grandes y las respuestas que crecen van en flujos de 1 MiB. *Descartado:* un protocolo propio sobre TCP, que obliga a programar plazos, cancelación y errores sin ganar ninguna garantía, y HTTP con JSON, que deja a mano lo mismo. («Cómo se comunican los procesos», «Qué interfaz se ofrece».) G21, G22.

**2. Identidad: cómo se identifica cada cosa.** Un almacén tiene un nombre lógico (`store-3`) separado del proceso que lo ejecuta (su encarnación, que crece en cada arranque) y de su dirección. Un objeto se identifica por el SHA-256 de su contenido, y una pista por el de su manifiesto. Una operación lleva un `op_id` que crea el cliente y un número de intento por petición. Un cliente o un nodo se identifica por su certificado, `dtn://PAPEL/NOMBRE`. *Descartado:* identificar un almacén por su dirección o su PID, que cambian al relanzarlo sin que cambien sus datos. («Cómo sabe cada cliente qué almacenes existen», «Dónde viven los metadatos de cada pista», «Cómo se observa el sistema», «Quién puede hacer qué».) G16, G25.

**3. Descubrimiento y arranque: cómo encuentra un proceso el sistema.** Con el archivo de miembros, el mismo para todos, que da la IP fija de cada almacén, y con su propio certificado (`cluster.sh env NOMBRE` deja ambos en el entorno). No hay servicio de descubrimiento que pueda caer. Al conectarse, el saludo comprueba nombre, S, N y versión del protocolo; un almacén comprueba lo mismo con los demás al arrancar. *Descartado:* un registro de servicios: si es único, es un punto único de fallo, y si se replica, necesita coordinación para un conjunto que no cambia. («Cómo sabe cada cliente qué almacenes existen».) G15, G17.

**4. Pertenencia: cómo se representan los participantes.** El conjunto es fijo: los S almacenes del archivo de miembros. Lo que cambia es quién responde, y no hay una vista común de eso: cada cliente tiene su detector (sospechoso o no) y cada almacén sus sondeos (callado o perdido). Dos vistas distintas no hacen daño, porque los objetos no cambian y reponer es idempotente. *Descartado:* la pertenencia por *gossip*, que añade sospechas falsas e información vieja en circulación para averiguar algo que ya se sabe: la lista. («Cómo sabe cada cliente qué almacenes existen», «Cómo se detecta que un almacén falla».) G18, G20.

**5. Propiedad del estado: quién tiene la autoridad.** Ningún nodo. Un objeto inmutable no tiene versiones, así que no hace falta nadie que ordene sus escrituras: cualquier copia con el hash correcto vale. Metadatos y manifiestos son objetos más, en los mismos almacenes. Cada almacén es la única autoridad sobre sus propias copias: solo él las borra. El estado del detector es de cada cliente y no sale de él. *Descartado:* un catálogo central, que es un punto único de fallo, y un catálogo con primario y respaldo, que hace falta si los metadatos se editan pero obliga a decidir quién es el primario tras una caída, es decir, a resolver un consenso. («Dónde viven los metadatos de cada pista», «Qué se hace con los objetos que nadie usa».) G23, G42.

**6. Durabilidad: cuándo se puede confirmar.** Un almacén confirma un objeto cuando está escrito con `fsync`, renombrado y con el directorio forzado. Una escritura del cliente confirma con N almacenes. Una subida está confirmada cuando su manifiesto, escrito el último, tiene N réplicas; una retirada, cuando su lápida tiene N. Un error en una escritura no dice que no ocurriera: es resultado incierto, y repetir es seguro. *Descartado:* confirmar sin `fsync`, que da por guardado lo que el sistema operativo aún no ha escrito, y un commit en dos fases del manifiesto, que deja a los almacenes bloqueados si cae el coordinador. («Cómo guarda un almacén sus objetos», «Cuándo se considera completa una subida».) G31–G34, G48.

**7. Replicación: qué se copia, dónde y por qué.** Todo objeto (segmentos, segmento inicial, original y manifiesto) tiene 3 réplicas de 5 almacenes, colocadas por *rendezvous hashing*; las lápidas van a los 5. Es la combinación más pequeña que tolera dos caídas al leer y al escribir, sin quórums, porque no hay versiones que reconciliar. *Descartado:* los quórums, que para tolerar lo mismo necesitan 5 copias de cada objeto, y colocar por el módulo del hash, que no dice dónde escribir cuando ese almacén está caído. («Cuántas copias guardar de cada objeto y en cuántos almacenes», «En qué almacenes se coloca cada réplica», «Cómo se retira una pista».) G1, G4, G40.

**8. Consistencia: qué historias puede ver un cliente.** Un objeto se ve entero o no se ve; nunca en otra versión. Una búsqueda completa que empieza después de que una subida se confirmó la devuelve, y una que empieza después de que una retirada se confirmó ya no (G23, G38). Lo que un cliente sí puede ver: una pista visible sin estar confirmada (G33), una búsqueda incompleta a la que le faltan pistas, que lo dice, y, con 3 o más almacenes inalcanzables o en el lado pequeño de una partición, una retirada que todavía no le ha llegado (G46). La retirada es monótona: una vez vista en todos los almacenes, nadie vuelve a ver la pista. Cada cliente guarda su historia en `DTN_HISTORY_FILE` para comprobarlo. *Descartado:* permitir la edición de una pista, que obligaría a ordenar versiones entre réplicas. («Dónde viven los metadatos de cada pista», «Cómo se retira una pista», «Qué pasa durante una partición»; contract.md, § 2.6.)

**9. Reintentos: qué es seguro repetir.** Todo: leer no tiene efectos, escribir un objeto con el mismo hash deja un solo archivo, una subida repetida da el mismo identificador y una retirada ya cubierta no escribe otra lápida. Los duplicados se detectan por el contenido, no por el `op_id`. Repetir lo decide solo la aplicación, con espera exponencial y variación aleatoria, y dentro de un presupuesto por cliente. *Descartado:* repetir en el mismo almacén sin espera, que multiplica la carga de uno que ya no responde, y los reintentos automáticos de gRPC, que no saben qué es seguro repetir. («Cuándo se considera completa una subida», «Qué hace el reproductor cuando una lectura falla», «Qué hace un almacén cuando está al máximo de peticiones».) G14, G21, G34.

**10. Detección de fallos: cómo se produce la sospecha y qué cambia.** Dos decisiones distintas. Cada cliente estima la latencia de cada almacén (Jacobson y Karels): el que vence su plazo de sospecha, corta la conexión o la rechaza pasa a sospechoso, deja de ser el preferido y se readmite cuando responde a un sondeo. Es rápido, local y no mueve datos. Cada almacén sondea a los demás y da por **perdido** al que lleva `DTN_STORE_LOST_SECONDS` sin responder: es lento, porque eso sí mueve datos. Un rechazo por saturación no es un fallo. *Descartado:* un plazo fijo: demasiado largo cuando todo va bien y demasiado corto bajo carga. («Cómo se detecta que un almacén falla».) G7, G52, G54.

**11. Política de partición: qué lado sigue con trabajo autoritativo.** Leer, en los dos lados. Subir y retirar exigen N = 3 almacenes alcanzables, que es mayoría de 5, así que solo un lado puede hacerlo. No hay escrituras contradictorias que reconciliar al sanar, solo copias y lápidas que faltan. *Descartado:* escribir en los dos lados y completar después, porque una pista confirmada con dos copias se puede perder antes de sanar, y parar el lado pequeño, porque dejaría sin música a quien tiene las copias a su alcance. («Qué pasa durante una partición».) G64–G67.

**12. Recuperación: qué pasa cuando un nodo vuelve.** Un almacén caído lo relanza su supervisor con el mismo nombre lógico y una encarnación nueva; toma el bloqueo de su carpeta, reconstruye el índice desde el disco y solo entonces responde. Nada de lo que guardaba puede estar desactualizado, como mucho le falta algo, y eso lo repone la reparación. Un nodo entero vuelve cuando el operador lo arranca; si vuelve sin disco, responde con el inventario vacío y la reparación le repone lo que falte para N. *Descartado:* la política de reinicio de Docker, que decide fuera del sistema y sin dejar registro, y no relanzar, que obligaría a copiar por la red todo lo que el almacén ya tiene en su disco. («Qué pasa cuando un almacén cae y vuelve».) G48, G56.

**13. Reconciliación: cómo se reparan las réplicas.** Las réplicas no pueden divergir, porque no cambian: solo pueden faltar, sobrar o estar dañadas. Cada almacén compara inventarios con los demás en una sola petición (`survey`) cada `DTN_REPAIR_INTERVAL_SECONDS` y cuando alguien cae, vuelve o se pierde; repone lo que le toca, releva a quien no consigue copiar lo suyo, aparta a cuarentena lo dañado para que se reponga y recorta sus copias de más cuando responden todos. *Descartado:* un agente único de reparación, porque su nodo puede ser uno de los dos caídos, y reparar solo al leer, que nunca repone lo que nadie escucha. («Cómo se recupera la redundancia perdida», «Cómo se detecta la corrupción».) G50, G52–G57.

**14. Planificación: quién decide dónde corre el trabajo. No aplica.** No hay trabajos que repartir entre nodos: cada almacén corre en un nodo fijo, con su disco; el trabajo de una reproducción o una subida corre en el cliente que la pide; y la reparación la hace el almacén que tiene la copia. Dónde va cada réplica no es planificación sino colocación de datos, y la decide una función pura (decisión 7). Un planificador sería un componente que puede caer y que no tendría nada que elegir. Lo más parecido, el reparto entre réplicas al leer, lo decide cada cliente con sus propias peticiones en curso («De qué réplica se lee»).

**15. Contrapresión: qué impide que la sobrecarga crezca sin límite.** Cada almacén atiende como mucho `DTN_STORE_CONCURRENCY` peticiones, de ellas `DTN_BACKGROUND_CONCURRENCY` de fondo, y rechaza las demás en el acto; el cliente pide a otra réplica o espera. Cada reproducción pide solo lo que cabe en su ventana; cada subida escribe como mucho `DTN_UPLOAD_PARALLELISM` objetos a la vez; los reintentos y duplicaciones tienen presupuesto; una subida tiene tamaño y duración máximos. Nada se pone en cola sin límite. *Descartado:* poner en cola lo que no cabe: el cliente no distingue un almacén saturado de uno lento y espera hasta su plazo. («Cuántas peticiones atiende a la vez un almacén», «Qué hace un almacén cuando está al máximo de peticiones», «Cuánto audio se pide por adelantado», «Cómo se escribe durante una subida».) G14, G51.

**16. Observabilidad: qué evidencia muestra cada cambio y cada fallo.** Cada proceso escribe una línea JSON por evento con `node`, `incarnation`, `op_id` y `attempt`; el almacén, dos por petición (llegada y resultado) y una por cada conexión o petición rechazada. `cluster.sh trace OP_ID` reúne los de todos los procesos. `stats` da por almacén peticiones en curso, rechazos, latencias y lo que hizo la reparación. Cada cliente guarda la historia de sus operaciones, y `logs/faults.jsonl` la de los fallos provocados. Las reproducciones emiten sus eventos (`source_switch`, `stall_start`…). *Descartado:* un sistema de trazas con su propio colector: un servicio más que puede caer para obtener lo que ya da el `op_id`. («Cómo se observa el sistema».)

**17. Seguridad: quién puede hacer qué y cómo se hace cumplir.** TLS mutuo en todas las conexiones, con una autoridad propia y el papel en el certificado. Cada almacén comprueba el papel antes de cada petición y, al escribir, la clase del objeto, que solo conoce por sus bytes. Nadie puede pedir a un almacén que borre. *Descartado:* una clave compartida, con la que cualquiera podría hacerlo todo, y los tokens, que no identifican a los almacenes entre sí. («Quién puede hacer qué».) G44, G68–G72.

---

## 5. De Ray a la versión nativa

Qué hacía Ray por el prototipo (el mapa de dependencias del prototipo, [middleware.md](../middleware.md)), qué se podía poner en su lugar y qué hace ahora cada componente nativo. Lo que ya era código propio en el prototipo (colocación, detector, cambio de fuente, reproducción, reparación, durabilidad e idempotencia) no cambia de diseño: solo cambia cómo le llega cada llamada.

| Requisito | Prototipo (Ray) | Candidatos nativos | Elegido | Razón y coste |
|---|---|---|---|---|
| Cada almacén en su propio proceso, separado del cliente | Actores (`@ray.remote`); `raylet` arranca el proceso | Procesos de una máquina; espacios de nombres de red; un contenedor por nodo; máquinas virtuales | Un contenedor por nodo con `dtn-node` y `dtn-store` (`deploy/cluster.sh`, `cmd/dtn-node`) | Permite apagar un nodo entero y dañar su red. Coste: los nodos comparten la máquina física. |
| Encontrar un almacén por su nombre | Actores con nombre registrados en `gcs_server`; `ray.get_actor` | Lista estática; registro con *leases*; *gossip* | Archivo de miembros con IP fijas, saludo y certificado con el nombre (`internal/members`, `rpc.Conn.Handshake`, `Credentials.Client`) | El conjunto no cambia, así que una lista fija es más simple y no puede caer. Coste: cambiar una dirección exige editar el archivo. |
| Que la caída de un proceso no deje al sistema sin nadie que encuentre ni relance almacenes | No se cumplía: `gcs_server` único; si cae, a los 60 s se cierran todos los procesos de Ray | Registro replicado; ningún componente central | Ningún componente central: cada proceso lee el archivo de miembros y cada nodo tiene su supervisor | Desaparece el punto único de fallo del middleware. |
| Los almacenes siguen vivos al terminar la orden que los arrancó | `lifetime="detached"` | Servicio del sistema operativo; contenedor independiente | Contenedores creados por `cluster.sh up`, independientes de cualquier orden | Ninguna orden `dtn` es padre de un almacén. |
| No arrancar dos veces el mismo almacén | `get_if_exists=True` en el registro de actores | Registro único; bloqueo de la carpeta | Bloqueo exclusivo `flock` de la carpeta (`Store.lock`) y un certificado por nombre | Protege también de un volumen montado por error en dos nodos. |
| Relanzar un almacén caído | `max_restarts=-1`: `gcs_server` lo reconstruye y `raylet` lo arranca | Política de reinicio de Docker; servicio del sistema; supervisor propio; nadie | Supervisor propio con espera creciente (`supervise`); Docker con `--restart no` | La decisión queda en el sistema y se registra. Vuelve en 0,1 s. Coste: un nodo entero no vuelve solo. |
| Llevar una petición y sus bytes a un almacén | `.remote()`: serialización de Ray por una conexión directa | Protocolo propio sobre TCP; HTTP con JSON; gRPC | gRPC con Protocol Buffers, una conexión por almacén (`rpc.Dial`) | Tipos, plazos, cancelación y flujos sin programarlos. Coste: hay que apagar lo que gRPC decide solo y vigilar las conexiones con `keepalive`. |
| Mover objetos grandes | Hasta 100 KiB en el mensaje; los mayores, por el almacén de objetos compartido de la máquina | Mensaje único con un límite alto; troceo propio; flujo | Flujo de trozos de 1 MiB en `put` y `get`; `search`, `inventory` y `survey` también en flujo | Ningún objeto entero en memoria y ninguna respuesta pasa del límite de 4 MiB de gRPC. |
| Pedir a varios almacenes a la vez y esperar con plazo | `ObjectRef` y `ray.wait` | Hilos con colas; tareas ligeras con canales y contextos | Tareas de Go, canales y contextos con plazo (`scatter`, `GetTraced`, `alarm`) | Un plazo vencido termina la espera y la petición. |
| Anular la petición duplicada que sobra | `ray.cancel`: solo anula la que espera hilo | Cancelar en el acto; dejarla hasta su plazo | La cancelación de gRPC llega al almacén, pero la que pierde se deja hasta su plazo de sospecha (`Cluster.linger`) | Cancelándola enseguida, un almacén colgado nunca llegaría a sospechoso. Coste: una réplica lenta termina de enviar algo que ya no hace falta. |
| Errores con significado entre procesos | Ray serializa la excepción con su clase y sus campos | Códigos HTTP; estado de gRPC con detalle | Código de estado de gRPC y un detalle con la clase, la saturación y el `op_id` (`toStatus`, `fromStatus` en `internal/rpc/rpc.go`) | `NotFound`, `Unavailable`, `Corrupt`, `Invalid`, `Conflict` y `Forbidden` llegan como tales. |
| Enterarse de que un almacén cayó | `RayActorError`: `raylet`, su padre, lo ve morir | Latidos; plazos; errores de conexión | Conexión rechazada, conexión cortada o plazo vencido cuentan como fallo en el detector; `keepalive` cada 10 s | No hay ningún padre común que vea morir a un almacén. |
| Enterarse de que un almacén se colgó | Ninguno: Ray no lo detecta | Plazo fijo; plazo adaptativo | Detector adaptativo por almacén con sospecha y readmisión (`internal/detector`), y sondeos de los almacenes | Lo mismo que ya hacía el prototipo, ahora también para las caídas. |
| No repetir sin saber si es seguro | `max_task_retries=0` | Reintentos de gRPC; reintentos de la aplicación | Reintentos de gRPC apagados; repite solo la aplicación, con presupuesto (`WithDisableRetry`, `budget`) | Solo la aplicación sabe qué es idempotente. |
| Limitar la concurrencia de un almacén y rechazar al saturarse | `max_concurrency`: hilos y una cola; Ray no responde «ocupado» | Cola sin límite; cola acotada; rechazo inmediato | Rechazo inmediato con `Unavailable` de saturación y límite aparte para el trabajo de fondo (`Store.admit`) | El cliente se entera enseguida y pide a otra réplica. |
| Provocar los fallos del modelo de fallos | La administración pide el PID al actor y le envía señales; Ray lo relanza | Señales a procesos; reglas de red dentro de cada nodo; las dos | `cluster.sh`: `crash`, `freeze`, `resume`, `kill`, `start`, `lose-disk`, `corrupt`, `netem`, `mute`, `partition`, `heal`, con `dtn-faults` para la red | Se añaden la caída de un nodo entero y los fallos de red, que el prototipo no podía provocar. |
| Arrancar aunque las CPU estén reservadas | `num_cpus=0` | Ninguno: el problema lo creaba el planificador de Ray | No hace falta: no hay reparto de recursos | Cada almacén tiene su propio nodo. |
| Cada almacén corre donde están sus datos | El planificador de Ray, con un solo nodo | Planificador; asignación fija | Asignación fija: cada nodo es un contenedor con su volumen y su IP | Sin planificador (decisión 14). |
| El código del sistema en cada proceso | `runtime_env` con `py_modules` | Copiar los programas a cada nodo; una imagen | Una imagen con los ejecutables de Go (`deploy/Dockerfile`), y la versión del protocolo en el saludo | Todos los nodos ejecutan la misma versión, y uno de otra versión no se entiende con los demás. |
| Registros para diagnosticar cada petición | Los actores escriben en los registros de la sesión de Ray; los clientes, en `DTN_LOG_FILE` | Colector de trazas; registros estructurados | Una línea JSON por evento en cada proceso, con `op_id` e intento; `cluster.sh trace` los reúne | No hace falta otro servicio: el `op_id` une los registros. |
| Identidad y permisos | Ninguno: todo en una máquina de confianza | Clave compartida; tokens; TLS mutuo | TLS mutuo con el papel en el certificado (`internal/identity`, `internal/rpc/access.go`) | Los almacenes se autentican entre sí con la misma garantía. Coste: emitir y repartir certificados, sin revocación. |
| Reparar la redundancia | Un agente de reparación único, un actor que Ray relanza | Agente único; varios con un responsable elegido; dentro de cada almacén | Dentro de cada almacén (`internal/repair`) | Mientras quede un almacén vivo, hay quien repare. Coste: cada almacén pide los inventarios de los demás. |
